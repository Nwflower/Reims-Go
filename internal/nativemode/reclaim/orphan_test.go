package reclaim

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

type ownerMessage struct {
	Access   BrokerAccess
	Watchdog journal.ProcessIdentity
}

func TestBrokerOwnerChild(t *testing.T) {
	role := os.Getenv("REIMS_TEST_RM_OWNER")
	if role == "" {
		return
	}
	if role == "watchdog" {
		time.Sleep(time.Minute)
		return
	}
	var msg ownerMessage
	if err := json.NewDecoder(os.Stdin).Decode(&msg); err != nil {
		t.Fatal(err)
	}
	client, err := DialBroker(t.Context(), msg.Access, false)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.BindWatchdog(t.Context(), msg.Watchdog); err != nil {
		t.Fatal(err)
	}
	if err := client.conn.Call("register_and_shutdown", []TargetApp{{PID: 123, CreateTime100ns: 999}}, nil); err != nil {
		t.Fatal(err)
	}
	os.Exit(17) // Crash without closing the session or sending a final RPC.
}

func TestHungBrokerExitsWhenBothOwnersDie(t *testing.T) {
	testBrokerOwnerExit(t, true)
}

func TestWatchdogRestartsBrokerSessionAfterOwnerCrash(t *testing.T) {
	testBrokerOwnerExit(t, false)
}

func testBrokerOwnerExit(t *testing.T, blockShutdown bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	j := journal.NewSessionJournal("")
	j.Reclaim = journal.ReclaimSection{Tier: TierARM, Apps: []journal.AppReclaimEntry{{Phase: journal.WALCommitted}}}
	var agent, watchdog *exec.Cmd
	var message *json.Encoder
	for _, role := range []string{"watchdog", "agent"} {
		if role == "watchdog" && !blockShutdown {
			// The test process is the surviving watchdog. The agent and broker
			// have distinct kernel identities and their own IPC connections.
			j.Watchdog.PID = uint32(os.Getpid())
			j.Watchdog.CreateTime100ns, _ = journal.ProcessCreateTime100ns(j.Watchdog.PID)
			continue
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestBrokerOwnerChild$")
		cmd.Env = append(os.Environ(), "REIMS_TEST_RM_OWNER="+role)
		cmd.Stderr = os.Stderr
		if role == "agent" {
			p, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			message = json.NewEncoder(p)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()
		id := journal.ProcessIdentity{PID: uint32(cmd.Process.Pid)}
		id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
		if role == "agent" {
			agent, j.Agent = cmd, id
		} else {
			watchdog, j.Watchdog = cmd, id
		}
	}
	store := journal.NewStore(root)
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	broker := exec.CommandContext(ctx, exe, "-test.run=^TestBrokerChild$")
	broker.Env = append(os.Environ(), "REIMS_TEST_BROKER_ROOT="+root)
	if blockShutdown {
		broker.Env = append(broker.Env, "REIMS_TEST_RM_SHUTDOWN_BLOCK=1")
	}
	broker.Stderr = os.Stderr
	out, err := broker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if broker.ProcessState == nil {
			_ = broker.Process.Kill()
			_ = broker.Wait()
		}
	}()
	var access BrokerAccess
	if err := json.NewDecoder(out).Decode(&access); err != nil {
		t.Fatal(err)
	}
	if err := message.Encode(ownerMessage{access, j.Watchdog}); err != nil {
		t.Fatal(err)
	}
	if !blockShutdown {
		if err := agent.Wait(); err == nil || agent.ProcessState.ExitCode() != 17 {
			t.Fatal("expected supervisor crash after RM shutdown", err)
		}
		client, err := DialBroker(ctx, access, true)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		j.BeginRecovery("watchdog", journal.NowFileTime100ns())
		if err := RestartWithBroker(ctx, store, &j, client); err != nil || j.BrokerLost {
			t.Fatal("failed to recover the original RM session", err)
		}
		if _, err := os.Stat(filepath.Join(root, string(journal.WALRestorePending))); err != nil {
			t.Fatal("RM restart missing", err)
		}
		if err := client.CloseSession(ctx); err != nil {
			t.Fatal(err)
		}
		if err := broker.Wait(); err != nil {
			t.Fatal(err)
		}
		return
	}
	for {
		if _, err := os.Stat(filepath.Join(root, string(journal.WALCommitted))); err == nil {
			break
		}
		if ctx.Err() != nil || !prociso.MatchesProcess(j.Agent.PID, j.Agent) {
			t.Fatal("agent did not reach blocking RM call")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := agent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = agent.Wait()
	time.Sleep(100 * time.Millisecond)
	if !prociso.MatchesProcess(access.Identity.PID, access.Identity) {
		t.Fatal("broker exited with watchdog alive")
	}
	if err := watchdog.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = watchdog.Wait()
	start := time.Now()
	bounded, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	if err := prociso.WaitProcessExit(bounded, access.Identity.PID, uint64(access.Identity.CreateTime100ns)); err != nil {
		t.Fatal("broker stranded behind RM lock", err)
	}
	if err := broker.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("blocked broker released after both owners exited in %s", time.Since(start))
}
