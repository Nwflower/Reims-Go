package reclaim

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

type testRestartSession struct{ root string }

func (s testRestartSession) EndSessionOnly() error {
	return os.WriteFile(filepath.Join(s.root, "ended"), nil, 0600)
}

func (s testRestartSession) expect(phase journal.WALPhase) error {
	j, ok, err := journal.NewStore(s.root).Load()
	if err != nil || !ok || len(j.Reclaim.Apps) != 1 || j.Reclaim.Apps[0].Phase != phase {
		return fmt.Errorf("expected persisted %s before RM action: %v", phase, err)
	}
	return os.WriteFile(filepath.Join(s.root, string(phase)), nil, 0600)
}
func (s testRestartSession) ShutdownRegistered() error {
	if err := s.expect(journal.WALCommitted); err != nil {
		return err
	}
	if os.Getenv("REIMS_TEST_RM_SHUTDOWN_BLOCK") == "1" {
		time.Sleep(30 * time.Second)
	}
	return nil
}
func (s testRestartSession) RestoreAndEnd() error {
	if os.Getenv("REIMS_TEST_RM_HANG") == "1" {
		time.Sleep(30 * time.Second)
	}
	return s.expect(journal.WALRestorePending)
}

// Run real authenticated IPC in a separate process, substituting only the
// OS Restart Manager calls. No desktop applications or registry are touched.
func TestBrokerChild(t *testing.T) {
	root := os.Getenv("REIMS_TEST_BROKER_ROOT")
	if root == "" {
		return
	}
	j, ok, err := journal.NewStore(root).Load()
	if err != nil || !ok {
		t.Fatal(err)
	}
	b := brokerService{agent: j.Agent, done: make(chan struct{}), prepare: func(targets []TargetApp, _ map[uint32]bool) (restartSession, error) {
		if len(targets) != 1 || targets[0].PID != 123 || targets[0].CreateTime100ns != 999 {
			return nil, ErrRMUnverified
		}
		return testRestartSession{root}, nil
	}}
	if err := b.serve(t.Context(), func(a BrokerAccess) error { return json.NewEncoder(os.Stdout).Encode(a) }); err != nil {
		t.Fatal(err)
	}
}

func TestBrokerRecovery(t *testing.T) {
	for _, kind := range []string{"normal", "agent-crash", "broker-crash", "broker-hang", "partial-close", "close-only"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			root := t.TempDir()
			store := journal.NewStore(root)
			j := journal.NewSessionJournal("")
			if err := j.SetCurrentAgentIdentity(); err != nil {
				t.Fatal(err)
			}
			if err := store.Save(&j); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestBrokerChild$")
			cmd.Env = append(os.Environ(), "REIMS_TEST_BROKER_ROOT="+root)
			if kind == "broker-hang" {
				cmd.Env = append(cmd.Env, "REIMS_TEST_RM_HANG=1")
			}
			cmd.Stderr = os.Stderr
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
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
			var access BrokerAccess
			if err := json.NewDecoder(bufio.NewReader(pipe)).Decode(&access); err != nil {
				t.Fatal(err)
			}
			agent, err := DialBroker(ctx, access, false)
			if err != nil {
				t.Fatal(err)
			}
			defer agent.Close()
			if err := agent.BindWatchdog(ctx, j.Agent); err != nil {
				t.Fatal(err)
			}
			wd, err := DialBroker(ctx, access, true)
			if err != nil {
				t.Fatal(err)
			}
			defer wd.Close()
			if replay, err := DialBroker(ctx, access, false); err == nil {
				replay.Close()
				t.Fatal("replayed broker ticket")
			}
			image := filepath.Join(root, "example.exe")
			if err := os.WriteFile(image, []byte("verified image"), 0600); err != nil {
				t.Fatal(err)
			}
			digest, err := HashFileSHA256(image)
			if err != nil {
				t.Fatal(err)
			}
			norm := journal.NormalizePath(image)
			var phases []journal.WALPhase
			var launches int
			e := TierBExecutor{AuthorizedImages: map[string]string{norm: digest}, Ops: TierBOps{
				save: func(j *journal.SessionJournal) error {
					phases = append(phases, j.Reclaim.Apps[0].Phase)
					return store.Save(j)
				},
				InspectProcess: func(pid uint32) (LiveProcessInfo, error) {
					return LiveProcessInfo{PID: pid, CreateTime100ns: 999, ImagePath: image, UserSID: j.UserSID, TSSessionID: j.TSSessionID}, nil
				},
				IsAlive: func(uint32, int64) (bool, error) { return kind == "partial-close", nil },
				FindSince: func(path string, since int64, _ uint32, _ string) ([]journal.ProcessIdentity, error) {
					if path != norm || since == 0 {
						return nil, errors.New("missing recovery boundary")
					}
					if _, err := os.Stat(filepath.Join(root, string(journal.WALRestorePending))); err == nil {
						return []journal.ProcessIdentity{{PID: 777}}, nil
					}
					return nil, nil
				},
				start: func(string) (uint32, error) { launches++; return 888, nil },
			}}
			if _, err := e.CloseWithBroker(ctx, store, &j, []TargetApp{{PID: 123}}, nil, agent, false); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(phases, []journal.WALPhase{journal.WALIntentPending, journal.WALMutating, journal.WALCommitted}) {
				t.Fatal(phases)
			}
			client, owner := agent, "agent"
			if kind == "close-only" {
				if err := client.CloseSession(ctx); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "ended")); err != nil {
					t.Fatal("session not closed", err)
				}
				if _, err := os.Stat(filepath.Join(root, string(journal.WALRestorePending))); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("close restarted apps")
				}
				return
			}
			if kind == "agent-crash" {
				agent.Close()
				client, owner = wd, "watchdog"
				disk, ok, err := store.Load()
				if err != nil || !ok {
					t.Fatal(err)
				}
				j = *disk
			}
			if kind == "broker-crash" {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
			}
			j.BeginRecovery(owner, journal.NowFileTime100ns())
			restart := ctx
			if kind == "broker-hang" {
				var stop context.CancelFunc
				restart, stop = context.WithTimeout(ctx, 250*time.Millisecond)
				defer stop()
			}
			if err := RestartWithBroker(restart, store, &j, client); err != nil {
				t.Fatal(err)
			}
			if kind == "broker-hang" {
				if !errors.Is(restart.Err(), context.DeadlineExceeded) {
					t.Fatal("expected bounded restart timeout")
				}
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
			}
			for range 2 {
				if err := e.RecoverApps(store, &j, owner); err != nil {
					t.Fatal(err)
				}
			}
			wantPID, wantLaunch := uint32(777), 0
			lost := kind == "broker-crash" || kind == "broker-hang"
			if lost {
				wantPID, wantLaunch = 888, 1
			}
			if kind == "partial-close" {
				wantPID = 123
			}
			if j.BrokerLost != lost || j.HasPendingItems() || j.Reclaim.Apps[0].RestoredPID != wantPID || launches != wantLaunch {
				t.Fatalf("recovery %+v launches=%d", j, launches)
			}
			if !lost {
				if err := client.CloseSession(ctx); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTrustedLaunchNamesRolesAndPins(t *testing.T) {
	for _, name := range []string{"reims-go.exe", "reims-go-v1.2.3.exe"} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte("test image"), 0600); err != nil {
			t.Fatal(err)
		}
		digest, err := HashFileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		if !desktopName.MatchString(name) || !IsDenylistedImage(path) {
			t.Fatal(name)
		}
		if _, err := validateExecutable(path, digest, true); err != nil {
			t.Fatal(err)
		}
		if _, err := validateAuthorizedImagePath(path, digest); err == nil {
			t.Fatal("generic manifest bypass")
		}
		if _, err := LaunchTrustedRole(path, strings.Repeat("1", 64), RoleDesktopDefault); err == nil {
			t.Fatal("forged pin")
		}
		if _, err := LaunchTrustedRole(path, digest, TrustedLaunchRole("--desktop-ui --exec anything")); !errors.Is(err, ErrUnauthorizedRelaunch) {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"reims-go-.exe", "explorer.exe", "reims-go.cmd", "reims-go-v1.exe --exec.exe"} {
		if _, err := LaunchTrustedRole(filepath.Join(t.TempDir(), name), strings.Repeat("a", 64), RoleDesktopUI); !errors.Is(err, ErrUnauthorizedRelaunch) {
			t.Fatal(name, err)
		}
	}
	for role, want := range map[TrustedLaunchRole]string{RoleDesktopDefault: "", RoleDesktopUI: "--desktop-ui", RoleHostSupervisor: "run", RoleWatchdog: "watchdog-daemon", RoleRMBroker: "rm-broker"} {
		args, err := role.Arguments()
		if err != nil || strings.Join(args, " ") != want || len(args) > 1 {
			t.Fatal(role, args, err)
		}
	}
}
