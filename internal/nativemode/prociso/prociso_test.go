package prociso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

func TestDialProcessRejectsMismatchedServerBeforeTicket(t *testing.T) {
	id := journal.ProcessIdentity{PID: uint32(os.Getpid())}
	id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
	tickets := journal.NewTicketStore(30 * time.Second)
	ticket, err := tickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewLocalIPCServer(journal.GenerateSessionID(), tickets, func(peer PeerIdentity, req IPCRequest) IPCResponse {
		return IPCResponse{OK: MatchesProcess(peer.PID, id)}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for _, wrong := range []journal.ProcessIdentity{{PID: id.PID, CreateTime100ns: id.CreateTime100ns + 1}, {PID: id.PID + 1, CreateTime100ns: id.CreateTime100ns}} {
		if MatchesProcess(id.PID, wrong) {
			t.Fatal("wrong peer matched")
		}
		if c, err := DialProcessIPC(t.Context(), srv.Endpoint(), ticket, wrong); !errors.Is(err, ErrIPCUnauthorized) {
			if c != nil {
				c.Close()
			}
			t.Fatalf("wrong server accepted %v", err)
		}
	}
	c, err := DialProcessIPC(t.Context(), srv.Endpoint(), ticket, id)
	if err != nil {
		t.Fatal("identity mismatch leaked ticket", err)
	}
	defer c.Close()
	if err := c.Call("ping", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSpawnPublicationChild(t *testing.T) {
	if os.Args[len(os.Args)-1] == "hold-for-publication" {
		time.Sleep(30 * time.Second)
	}
}

func TestFailedSpawnPublicationReapsChild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"stdio", "null"} {
		t.Run(mode, func(t *testing.T) {
			job, err := NewRuntimeJob()
			if err != nil {
				t.Fatal(err)
			}
			defer job.Close()
			injected := errors.New("cannot save VMM identity")
			var id journal.ProcessIdentity
			reject := func(pid uint32, ct int64) error {
				id = journal.ProcessIdentity{PID: pid, CreateTime100ns: ct}
				if !MatchesProcess(pid, id) {
					return errors.New("unverified child")
				}
				return injected
			}
			args := []string{"-test.run=^TestSpawnPublicationChild$", "--", "hold-for-publication"}
			if mode == "stdio" {
				_, err = SpawnInRuntimeJobWithStdio(job, exe, args, "", reject)
			} else {
				_, err = SpawnInRuntimeJobNullIO(job, exe, args, "", reject)
			}
			if !errors.Is(err, injected) {
				t.Fatal("expected WAL failure", id, err)
			}
			if live, err := journal.ProcessAliveCheck(id.PID, id.CreateTime100ns); live || err != nil {
				t.Fatal("child was not reaped before launch returned", id, err)
			}
		})
	}
}

func TestRuntimeJobKillsManagedChildOnClose(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows RuntimeJob integration test")
	}
	job, err := NewRuntimeJob()
	if err != nil {
		t.Fatalf("NewRuntimeJob: %v", err)
	}
	// Spawn a harmless long-running hidden wait child inside RuntimeJob via CREATE_SUSPENDED -> Assign -> Resume.
	comspec := os.Getenv("COMSPEC")
	if comspec == "" {
		comspec = `C:\Windows\System32\cmd.exe`
	}
	proc, err := SpawnInRuntimeJob(job, comspec, []string{"/c", "ping", "-n", "30", "127.0.0.1"}, "", true)
	if err != nil {
		job.Close()
		t.Fatalf("SpawnInRuntimeJob: %v", err)
	}
	defer proc.Close()

	// Closing RuntimeJob MUST deterministically terminate the child with zero orphans.
	job.Close()
	exited, err := proc.Wait(3 * time.Second)
	if err != nil || !exited {
		t.Fatalf("expected child pid=%d to terminate on RuntimeJob.Close(), exited=%v err=%v", proc.PID, exited, err)
	}
}

func TestLocalIPCSameUserTicketAuthAndReplayRejection(t *testing.T) {
	tickets := journal.NewTicketStore(30 * time.Second)
	endpoint := fmt.Sprintf("reims-nm-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	srv, err := NewLocalIPCServer(endpoint, tickets, func(peer PeerIdentity, req IPCRequest) IPCResponse {
		if req.Method == "ping" {
			b, _ := json.Marshal(map[string]any{"pong": true, "peer_pid": peer.PID})
			return IPCResponse{OK: true, Result: b}
		}
		return IPCResponse{OK: false, Error: "unknown method"}
	})
	if err != nil {
		t.Fatalf("NewLocalIPCServer: %v", err)
	}
	defer srv.Close()

	// 1. Valid single-use 256-bit ticket succeeds and verifies peer PID.
	tok, err := tickets.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	client, err := DialLocalIPC(srv.Endpoint(), tok)
	if err != nil {
		t.Fatalf("DialLocalIPC(valid): %v", err)
	}
	var pong struct {
		Pong    bool   `json:"pong"`
		PeerPID uint32 `json:"peer_pid"`
	}
	if err := client.Call("ping", nil, &pong); err != nil {
		client.Close()
		t.Fatalf("Call(ping): %v", err)
	}
	if !pong.Pong || pong.PeerPID != uint32(os.Getpid()) {
		client.Close()
		t.Fatalf("unexpected ping response: %+v", pong)
	}
	_ = client.Close()

	// 2. Replaying the same ticket MUST fail with ErrIPCUnauthorized.
	if _, err := DialLocalIPC(srv.Endpoint(), tok); !errors.Is(err, ErrIPCUnauthorized) {
		t.Fatalf("replayed ticket err = %v, want ErrIPCUnauthorized", err)
	}

	// 3. Oversized >64 KiB frame MUST be rejected cleanly.
	tok2, _ := tickets.Issue()
	c2, err := DialLocalIPC(srv.Endpoint(), tok2)
	if err != nil {
		t.Fatalf("DialLocalIPC(tok2): %v", err)
	}
	defer c2.Close()
	huge := strings.Repeat("A", MaxIPCFrameBytes+100)
	if err := c2.Call("ping", map[string]string{"blob": huge}, nil); !errors.Is(err, ErrIPCFrameTooLarge) {
		t.Fatalf("oversized frame err = %v, want ErrIPCFrameTooLarge", err)
	}

	// 4. Duplicate pipe name MUST fail (FILE_FLAG_FIRST_PIPE_INSTANCE on Windows).
	if runtime.GOOS == "windows" {
		if dup, err := NewLocalIPCServer(endpoint, tickets, func(PeerIdentity, IPCRequest) IPCResponse { return IPCResponse{OK: true} }); err == nil {
			dup.Close()
			t.Fatal("expected duplicate Windows named pipe creation to fail with FILE_FLAG_FIRST_PIPE_INSTANCE")
		}
	}

	// 5. Server.Close() MUST unblock promptly even while an authenticated client remains open.
	tok3, _ := tickets.Issue()
	c3, err := DialLocalIPC(srv.Endpoint(), tok3)
	if err != nil {
		t.Fatalf("DialLocalIPC(tok3): %v", err)
	}
	defer c3.Close()
	doneClose := make(chan struct{})
	go func() {
		srv.Close()
		close(doneClose)
	}()
	select {
	case <-doneClose:
	case <-time.After(3 * time.Second):
		t.Fatal("LocalIPCServer.Close() hung with active connected client")
	}
}

func TestLocalIPCCallContextUnblocksHungPeer(t *testing.T) {
	tickets := journal.NewTicketStore(30 * time.Second)
	endpoint := fmt.Sprintf("reims-nm-hung-%d-%d", os.Getpid(), time.Now().UnixNano())
	unblockServer := make(chan struct{})
	srv, err := NewLocalIPCServer(endpoint, tickets, func(PeerIdentity, IPCRequest) IPCResponse {
		// Simulate a hung Agent that accepts soft_exit and never replies!
		<-unblockServer
		return IPCResponse{OK: true}
	})
	if err != nil {
		t.Fatalf("NewLocalIPCServer: %v", err)
	}
	defer func() {
		close(unblockServer)
		srv.Close()
	}()

	tok, _ := tickets.Issue()
	client, err := DialLocalIPCContext(context.Background(), srv.Endpoint(), tok)
	if err != nil {
		t.Fatalf("DialLocalIPCContext: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = client.CallContext(ctx, "soft_exit", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallContext(hung peer) = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("CallContext took %s, expected prompt timeout cancellation", time.Since(start))
	}
}

func TestLocalIPCServerRecoversAfterMaxConcurrentConnections(t *testing.T) {
	tickets := journal.NewTicketStore(30 * time.Second)
	endpoint := fmt.Sprintf("reims-nm-cap-%d-%d", os.Getpid(), time.Now().UnixNano())
	srv, err := NewLocalIPCServer(endpoint, tickets, func(_ PeerIdentity, req IPCRequest) IPCResponse {
		return IPCResponse{OK: true, Result: req.Params}
	})
	if err != nil {
		t.Fatalf("NewLocalIPCServer: %v", err)
	}
	defer srv.Close()

	// Saturate all 4 pipe instances simultaneously.
	clients := make([]*LocalIPCClient, 0, 4)
	for i := 0; i < 4; i++ {
		tok, err := tickets.Issue()
		if err != nil {
			t.Fatalf("Issue(%d): %v", i, err)
		}
		c, err := DialLocalIPC(srv.Endpoint(), tok)
		if err != nil {
			t.Fatalf("DialLocalIPC(%d): %v", i, err)
		}
		clients = append(clients, c)
	}

	// Close one saturated client; acceptLoop MUST stay alive and accept a 5th client!
	_ = clients[0].Close()
	clients = clients[1:]

	var fifth *LocalIPCClient
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tok, err := tickets.Issue()
		if err != nil {
			t.Fatalf("Issue(5th): %v", err)
		}
		c, dErr := DialLocalIPC(srv.Endpoint(), tok)
		if dErr == nil {
			fifth = c
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fifth == nil {
		t.Fatal("5th client could not connect after releasing a slot (acceptLoop exited on capacity saturation)")
	}
	var out map[string]string
	if err := fifth.Call("echo", map[string]string{"slot": "recovered"}, &out); err != nil {
		t.Fatalf("5th client Call failed: %v", err)
	}
	if out["slot"] != "recovered" {
		t.Fatalf("5th client echo = %+v, want slot=recovered", out)
	}
	clients = append(clients, fifth)

	// Closing server while again saturated at 4/4 MUST unblock promptly!
	doneClose := make(chan struct{})
	go func() {
		srv.Close()
		close(doneClose)
	}()
	select {
	case <-doneClose:
	case <-time.After(3 * time.Second):
		t.Fatal("LocalIPCServer.Close() hung while saturated at max pipe instances")
	}
	for _, c := range clients {
		_ = c.Close()
	}
}

func TestSpawnInRuntimeJobWithStdioCapturesIdentityAndKillsOnJobClose(t *testing.T) {
	job, err := NewRuntimeJob()
	if err != nil {
		t.Fatalf("NewRuntimeJob: %v", err)
	}
	var exe string
	var args []string
	if runtime.GOOS == "windows" {
		exe = `C:\Windows\System32\cmd.exe`
		args = []string{"/C", "echo ready-line & ping -n 30 127.0.0.1 >nul"}
	} else {
		exe = "/bin/sh"
		args = []string{"-c", "echo ready-line; sleep 30"}
	}
	proc, err := SpawnInRuntimeJobWithStdio(job, exe, args, "", nil)
	if err != nil {
		job.Close()
		t.Fatalf("SpawnInRuntimeJobWithStdio: %v", err)
	}
	if proc.PID() <= 0 {
		job.Close()
		t.Fatalf("expected positive PID, got %d", proc.PID())
	}
	if runtime.GOOS == "windows" {
		wantCT, ok := journal.ProcessCreateTime100ns(uint32(proc.PID()))
		if !ok || wantCT <= 0 || proc.CreateTime100ns() != wantCT {
			job.Close()
			t.Fatalf("CreateTime100ns = %d, want exact raw FILETIME %d (ok=%v)", proc.CreateTime100ns(), wantCT, ok)
		}
	}
	buf := make([]byte, 64)
	n, err := proc.Stdout().Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "ready-line") {
		job.Close()
		t.Fatalf("stdout read = (%q, %v), want ready-line", string(buf[:n]), err)
	}
	// Closing RuntimeJob MUST deterministically kill the child and unblock Wait().
	job.Close()
	done := make(chan struct{})
	go func() {
		_, _ = proc.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StdioManagedProcess did not terminate promptly after RuntimeJob.Close()")
	}
	// Calling Wait() a second time MUST be idempotent and never panic/fail.
	_, _ = proc.Wait()
	_ = proc.Stdin().Close()
	_ = proc.Stdout().Close()
	_ = proc.Stderr().Close()
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func TestRunWithConnContextCommitsOnSuccessDespiteSimultaneousCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := runWithConnContext(ctx, nopCloser{}, func() error {
		// Simulate ctx expiring right after receipt write succeeded cleanly.
		cancel()
		return nil
	})
	if err != nil {
		t.Fatalf("runWithConnContext returned %v after fn succeeded cleanly, want nil", err)
	}
}

type changedProcDir struct{ os.FileInfo }

func (d changedProcDir) ModTime() time.Time { return d.FileInfo.ModTime().Add(time.Second) }

func TestLinuxRecheckProcMtime(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux procfs")
	}
	p := &ManagedProcess{PID: uint32(os.Getpid())}
	waiter := any(p).(interface {
		waitLinuxExit(context.Context, uint64, func(string) (os.FileInfo, error)) error
	})
	ct, ok := journal.ProcessCreateTime100ns(p.PID)
	if !ok {
		t.Fatal("missing creation time")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	calls := 0
	err := waiter.waitLinuxExit(ctx, uint64(ct), func(path string) (os.FileInfo, error) {
		st, err := os.Stat(path)
		calls++
		if calls == 2 && err == nil {
			return changedProcDir{st}, nil
		}
		return st, err
	})
	if err != nil || calls != 2 {
		t.Fatalf("mtime recheck: calls=%d err=%v", calls, err)
	}
}

func TestPipeEarlyDisconnectRecovery(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("named pipes")
	}
	tickets := journal.NewTicketStore(time.Minute)
	srv, err := NewLocalIPCServer(fmt.Sprintf("disconnect-%d-%d", os.Getpid(), time.Now().UnixNano()), tickets,
		func(_ PeerIdentity, req IPCRequest) IPCResponse { return IPCResponse{OK: req.Method == "ping"} })
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for range 12 {
		for {
			f, err := os.OpenFile(srv.Endpoint(), os.O_RDWR, 0)
			if err == nil {
				_ = f.Close() // drop the pipe before authentication
				break
			}
			if ctx.Err() != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
	}
	tok, err := tickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	for {
		client, err := DialLocalIPCContext(ctx, srv.Endpoint(), tok)
		if err == nil {
			defer client.Close()
			if err := client.CallContext(ctx, "ping", nil, nil); err != nil {
				t.Fatal(err)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown hung after early disconnects")
	}
}

func TestPipeRetryResetAndStop(t *testing.T) {
	if runtime.GOOS != "windows" {
		return
	}
	srv, err := NewLocalIPCServer(fmt.Sprintf("retry-%d-%d", os.Getpid(), time.Now().UnixNano()), journal.NewTicketStore(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	retry := any(srv).(interface {
		waitPipeRetry(int, <-chan struct{}) int
	})
	released := make(chan struct{}, 1)
	released <- struct{}{}
	if step := retry.waitPipeRetry(5, released); step != 0 {
		t.Fatalf("slot release left step %d", step)
	}
	if step := retry.waitPipeRetry(0, released); step != 1 {
		t.Fatalf("retry left step %d", step)
	}
	srv.Close()
	if step := retry.waitPipeRetry(5, released); step != -1 {
		t.Fatalf("closed server retried: %d", step)
	}
}

func TestUnixIPCCapAndAuthDeadline(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	tickets := journal.NewTicketStore(time.Minute)
	srv, err := NewLocalIPCServer(fmt.Sprintf("cap-%d-%d", os.Getpid(), time.Now().UnixNano()), tickets, func(PeerIdentity, IPCRequest) IPCResponse { return IPCResponse{OK: true} })
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	dial := func() net.Conn {
		c, err := net.Dial("unix", srv.Endpoint())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	tok, err := tickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	client, err := DialLocalIPC(srv.Endpoint(), tok)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	stalled := dial()
	for range 14 {
		dial()
	}
	checkClosed := func(c net.Conn, timeout time.Duration) {
		if err := c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("expected disconnect: %v", err)
		}
	}
	checkClosed(dial(), time.Second)
	checkClosed(stalled, 6*time.Second)
	if err := client.Call("ping", nil, nil); err != nil {
		t.Fatalf("authenticated session expired: %v", err)
	}
	tok, err = tickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := DialLocalIPC(srv.Endpoint(), tok)
	if err != nil {
		t.Fatalf("slot not returned: %v", err)
	}
	recovered.Close()
}

func TestManagedProcessWaitZeroDeterministicAfterExit(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	job, err := NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	proc, err := SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDoesNotExistForWaitZero$"}, t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	exited, err := proc.Wait(5 * time.Second)
	if err != nil || !exited {
		t.Fatalf("initial wait: exited=%v err=%v", exited, err)
	}
	for i := range 1000 {
		exited, err := proc.Wait(0)
		if err != nil || !exited {
			t.Fatalf("iteration %d: Wait(0) = (%v, %v), want (true, nil)", i, exited, err)
		}
	}
}
