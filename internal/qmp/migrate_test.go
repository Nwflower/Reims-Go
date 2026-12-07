package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func suspendToFileConn(ctx context.Context, c *Conn, vmstatePath string, onProgress func(MigrateProgress), seal func(*Conn) error) error {
	return suspendFile(ctx, c, vmstatePath, true, onProgress, seal)
}

func cancelIncompleteSuspend(ctx context.Context, c *Conn) bool {
	outcome, _ := reconcileSuspend(ctx, c, true, false)
	return outcome == suspendOutcomeIncomplete
}

func TestQueryStatusAt(t *testing.T) {
	t.Chdir(t.TempDir())
	socket := SocketPath(".")
	for _, tt := range []struct {
		name  string
		state VMStatus
		err   string
	}{
		{name: "running", state: VMStatus{Running: true, Status: "running"}},
		{name: "postmigrate", state: VMStatus{Status: "postmigrate"}},
		{name: "command failed", err: "status unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, recorded := startMockQMPOn(t, "unix", socket, func(req mockQMPReq) (map[string]any, bool) {
				if tt.err != "" {
					return map[string]any{"error": map[string]string{"class": "GenericError", "desc": tt.err}}, false
				}
				return map[string]any{"return": tt.state}, false
			})
			got, err := QueryStatusAt(context.Background(), socket)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("query status = %v, want %q", err, tt.err)
				}
			} else if err != nil || got != tt.state {
				t.Fatalf("query status = %+v, %v, want %+v", got, err, tt.state)
			}
			if cmds := recorded(); len(cmds) != 1 || cmds[0].Execute != "query-status" {
				t.Fatalf("QMP commands = %v, want only query-status", cmds)
			}
		})
	}
	t.Run("query deadline", func(t *testing.T) {
		_, recorded := startMockQMPOn(t, "unix", socket, func(req mockQMPReq) (map[string]any, bool) {
			return nil, false
		})
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := QueryStatusAt(ctx, socket); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("query status = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("query ignored the context deadline: %v", elapsed)
		}
		if cmds := recorded(); len(cmds) != 1 || cmds[0].Execute != "query-status" {
			t.Fatalf("QMP commands = %v, want only query-status", cmds)
		}
	})
}

func TestSuspendToFileUsesShortQMPSocket(t *testing.T) {
	t.Chdir(t.TempDir())
	vmDir := filepath.Join(".", strings.Repeat("x", 105))
	addr := SocketPathForVM(vmDir, "mac", ".")
	if err := os.MkdirAll(filepath.Dir(addr), 0o700); err != nil {
		t.Fatal(err)
	}
	const probeError = "stop before migration"
	_, recorded := startMockQMPOn(t, "unix", addr, func(req mockQMPReq) (map[string]any, bool) {
		return map[string]any{"error": map[string]string{"class": "GenericError", "desc": probeError}}, false
	})
	err := SuspendToFile(t.Context(), addr, vmDir, "state.tmp", nil, func([]string) error {
		t.Fatal("seal called after query-block failed")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), probeError) {
		t.Fatalf("suspend = %v, want QMP probe error from %q", err, addr)
	}
	if cmds := recorded(); len(cmds) != 1 || cmds[0].Execute != "query-block" {
		t.Fatalf("QMP commands = %v, want only query-block", cmds)
	}
}

func TestSuspendToFileRequiresSeal(t *testing.T) {
	if err := SuspendToFile(context.Background(), "unused.sock", t.TempDir(), "state", nil, nil); err == nil ||
		!strings.Contains(err.Error(), "seal callback") {
		t.Fatalf("suspend without a seal callback: %v", err)
	}
}

func TestSuspendMigrationFailedBeforeSeal(t *testing.T) {
	addr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		reply := map[string]any{}
		switch req.Execute {
		case "query-status":
			reply["status"] = "paused"
			reply["running"] = false
		case "query-migrate":
			reply["status"] = "failed"
			reply["error-desc"] = "write failed"
		case "quit":
			t.Error("QEMU would exit after an incomplete save")
		}
		return map[string]any{"return": reply}, false
	})
	ctx := context.Background()
	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = suspendToFileConn(ctx, c, "state.tmp", nil, func(*Conn) error {
		t.Error("an incomplete save reached seal")
		return nil
	})
	if !errors.Is(err, ErrIncompleteSuspend) || !strings.Contains(err.Error(), "write failed") {
		t.Fatalf("incomplete save = %v", err)
	}
}

func TestCancelIncompleteSuspendRechecksTerminalStatus(t *testing.T) {
	for _, terminal := range []string{"cancelled", "completed"} {
		t.Run(terminal, func(t *testing.T) {
			cancelled := false
			addr, recorded := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "query-migrate":
					status := "active"
					if cancelled {
						status = terminal
					}
					return map[string]any{"return": map[string]any{"status": status}}, false
				case "migrate_cancel":
					cancelled = true
				case "query-status":
					return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
				}
				return map[string]any{"return": map[string]any{}}, false
			})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			c, err := Dial(ctx, "tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			want := terminal == "cancelled"
			if got := cancelIncompleteSuspend(ctx, c); got != want {
				t.Fatalf("safe discard = %t, want %t", got, want)
			}
			cmds := recorded()
			if sawCont := len(cmds) > 0 && cmds[len(cmds)-1].Execute == "cont"; sawCont != want {
				t.Fatalf("unexpected rollback commands: %v", cmds)
			}
			if terminal == "completed" {
				assertMockQMPCommands(t, cmds, 1, "query-migrate,migrate_cancel,query-migrate,query-status")
			}
		})
	}
}

func TestAttachedFiles(t *testing.T) {
	vmDir := t.TempDir()
	disk := filepath.Join(vmDir, "disk.qcow2")
	parent := filepath.Join(vmDir, "base.qcow2")
	addr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		if req.Execute != "query-block" {
			t.Errorf("unexpected command: %s", req.Execute)
		}
		return map[string]any{"return": []map[string]any{
			{"device": "disk", "inserted": map[string]any{"image": map[string]any{
				"filename": disk, "backing-image": map[string]any{"filename": parent},
			}}},
			{"device": "empty", "inserted": nil},
		}}, false
	})
	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.AttachedFiles(vmDir)
	if err != nil || !slices.Equal(got, []string{parent, disk}) {
		t.Fatalf("attached files = %v, %v", got, err)
	}
}

func TestAttachedFilesRejectsTemporaryOverlay(t *testing.T) {
	addr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		return map[string]any{"return": []map[string]any{
			{"device": "installer", "inserted": map[string]any{"image": map[string]any{
				"filename": "json:temporary disk descriptor",
			}}},
		}}, false
	})
	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.AttachedFiles(t.TempDir()); err == nil || !strings.Contains(err.Error(), "installer uses a non-persistent") {
		t.Fatalf("temporary installer overlay = %v", err)
	}
}

func TestSuspendSealFailureDoesNotQuitSource(t *testing.T) {
	addr, recorded := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "query-status":
			return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
		case "query-migrate":
			return map[string]any{"return": map[string]any{"status": "completed"}}, false
		case "quit":
			t.Error("QEMU would exit with an unsealed snapshot")
		}
		return map[string]any{"return": map[string]any{}}, false
	})
	ctx := context.Background()
	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sealErr := errors.New("unable to publish state")
	if err := suspendToFileConn(ctx, c, "test.vmstate", nil, func(*Conn) error { return sealErr }); !errors.Is(err, sealErr) || errors.Is(err, ErrIncompleteSuspend) {
		t.Fatalf("suspend error = %v", err)
	}
	cmds := recorded()
	if len(cmds) == 0 || cmds[len(cmds)-1].Execute != "query-migrate" {
		t.Fatalf("unexpected commands: %+v", cmds)
	}
}

type mockQMPReq struct {
	Execute    string          `json:"execute"`
	Arguments  json.RawMessage `json:"arguments"`
	connection int
}

func startMockQMP(t *testing.T, handle func(req mockQMPReq) (reply map[string]any, closeAfter bool)) (string, func() []mockQMPReq) {
	t.Helper()
	return startMockQMPOn(t, "tcp", "127.0.0.1:0", handle)
}

func startMockQMPOn(t *testing.T, network, addr string, handle func(req mockQMPReq) (reply map[string]any, closeAfter bool)) (string, func() []mockQMPReq) {
	t.Helper()
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatalf("listen mock QMP: %v", err)
	}
	return ln.Addr().String(), serveMockQMP(t, ln, handle)
}

func serveMockQMP(t *testing.T, ln net.Listener, handle func(mockQMPReq) (map[string]any, bool)) func() []mockQMPReq {
	t.Helper()
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	var recorded []mockQMPReq
	go func() {
		for connection := 1; ; connection++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				_, _ = nc.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":2,"micro":0}},"capabilities":[]}}` + "\n"))
				sc := bufio.NewScanner(nc)
				for sc.Scan() {
					var req mockQMPReq
					if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
						return
					}
					if req.Execute == "qmp_capabilities" {
						_, _ = nc.Write([]byte(`{"return":{}}` + "\n"))
						continue
					}
					req.connection = connection
					mu.Lock()
					recorded = append(recorded, req)
					mu.Unlock()
					reply, closeAfter := handle(req)
					if reply != nil {
						b, _ := json.Marshal(reply)
						_, _ = nc.Write(append(b, '\n'))
					}
					if closeAfter {
						return
					}
				}
			}(conn)
		}
	}()
	return func() []mockQMPReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]mockQMPReq(nil), recorded...)
	}
}

func TestSuspendToFileHappyPath(t *testing.T) {
	polls := 0
	addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "stop", "migrate-set-capabilities", "migrate-set-parameters", "migrate":
			return map[string]any{"return": map[string]any{}}, false
		case "query-status":
			return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
		case "query-migrate":
			polls++
			if polls == 1 {
				return map[string]any{"return": map[string]any{
					"status": "active",
					"ram":    map[string]any{"transferred": 1024, "remaining": 1024, "total": 2048},
				}}, false
			}
			return map[string]any{"return": map[string]any{
				"status":     "completed",
				"total-time": 4500,
				"ram":        map[string]any{"transferred": 2048, "remaining": 0, "total": 2048},
			}}, false
		case "quit":
			return map[string]any{"return": map[string]any{}}, true
		default:
			t.Errorf("unexpected QMP command: %s", req.Execute)
			return map[string]any{"return": map[string]any{}}, false
		}
	})

	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	var progress []MigrateProgress
	if err := suspendToFileConn(context.Background(), c, `C:\VMs\mac\suspend.vmstate`, func(p MigrateProgress) {
		progress = append(progress, p)
	}, nil); err != nil {
		t.Fatalf("suspendToFileConn: %v", err)
	}
	if len(progress) != 2 || progress[1].Status != "completed" {
		t.Fatalf("unexpected progress: %+v", progress)
	}
	got := cmds()
	var names []string
	var sawBandwidthZero, sawChannels, sawDirectIO bool
	for _, r := range got {
		names = append(names, r.Execute)
		if r.Execute == "migrate-set-parameters" {
			var params map[string]any
			if err := json.Unmarshal(r.Arguments, &params); err != nil {
				t.Fatalf("unmarshal migrate-set-parameters: %v", err)
			}
			if bw, ok := params["max-bandwidth"].(float64); ok && bw == UnlimitedMigrationBandwidth {
				sawBandwidthZero = true
			}
			if ch, ok := params["multifd-channels"].(float64); ok && int(ch) == DefaultMultifdChannels {
				sawChannels = true
			}
			if dio, ok := params["direct-io"].(bool); ok && dio {
				sawDirectIO = true
			}
		}
	}
	want := "stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters,migrate,query-migrate,query-migrate,quit"
	if strings.Join(names, ",") != want {
		t.Fatalf("commands = %q, want %q", strings.Join(names, ","), want)
	}
	if !sawBandwidthZero || !sawChannels || !sawDirectIO {
		t.Fatalf("expected max-bandwidth=0 (%t), multifd-channels=%d (%t), direct-io=true (%t)",
			sawBandwidthZero, DefaultMultifdChannels, sawChannels, sawDirectIO)
	}
}

func TestSuspendToFileFallsBackWhenDirectIOUnsupported(t *testing.T) {
	addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "stop", "migrate-set-capabilities", "migrate":
			return map[string]any{"return": map[string]any{}}, false
		case "migrate-set-parameters":
			if strings.Contains(string(req.Arguments), `"direct-io":true`) {
				return map[string]any{"error": map[string]any{"class": "GenericError", "desc": "No build-time support for direct-io"}}, false
			}
			return map[string]any{"return": map[string]any{}}, false
		case "query-status":
			return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
		case "query-migrate":
			return map[string]any{"return": map[string]any{"status": "completed", "total-time": 1200}}, false
		case "quit":
			return map[string]any{"return": map[string]any{}}, true
		default:
			t.Errorf("unexpected QMP command: %s", req.Execute)
			return map[string]any{"return": map[string]any{}}, false
		}
	})

	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	if err := suspendToFileConn(context.Background(), c, `C:\VMs\mac\suspend.vmstate`, nil, nil); err != nil {
		t.Fatalf("suspendToFileConn with unsupported direct-io: %v", err)
	}
	var names []string
	for _, r := range cmds() {
		names = append(names, r.Execute)
	}
	want := "stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters,migrate,query-migrate,quit"
	if strings.Join(names, ",") != want {
		t.Fatalf("commands = %q, want %q", strings.Join(names, ","), want)
	}
}

func TestSuspendToFileRetriesBufferedOnlyForDirectIOFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		retry  bool
	}{
		{"open rejected", "Unable to open 'suspend.vmstate.tmp' with direct I/O", true},
		{"write rejected", "Unable to pwritev to file with direct I/O: The parameter is incorrect", true},
		{"disk full", "Unable to pwritev to file: The disk is full", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "stop", "migrate-set-capabilities", "migrate-set-parameters", "cont":
					return map[string]any{"return": map[string]any{}}, false
				case "query-status":
					return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
				case "migrate":
					attempts++
					return map[string]any{"return": map[string]any{}}, false
				case "query-migrate":
					if attempts == 1 {
						return map[string]any{"return": map[string]any{
							"status": "failed", "error-desc": tc.reason,
						}}, false
					}
					return map[string]any{"return": map[string]any{"status": "completed"}}, false
				case "quit":
					return map[string]any{"return": map[string]any{}}, true
				default:
					t.Errorf("unexpected QMP command: %s", req.Execute)
					return map[string]any{"return": map[string]any{}}, false
				}
			})

			ctx := context.Background()
			c, err := Dial(ctx, "tcp", addr)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer c.Close()

			err = suspendToFileConn(ctx, c, `C:\VMs\mac\suspend.vmstate`, nil, nil)
			wantAttempts := 1
			if tc.retry {
				wantAttempts = 2
				if err != nil {
					t.Fatalf("buffered retry failed: %v", err)
				}
			} else if !errors.Is(err, ErrIncompleteSuspend) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected original write error, got %v", err)
			}

			gotAttempts := 0
			var disabledDirectIO, resumed bool
			for _, req := range cmds() {
				switch req.Execute {
				case "migrate":
					gotAttempts++
				case "migrate-set-parameters":
					disabledDirectIO = disabledDirectIO || strings.Contains(string(req.Arguments), `"direct-io":false`)
				case "cont":
					resumed = true
				}
			}
			if gotAttempts != wantAttempts || disabledDirectIO != tc.retry || resumed == tc.retry {
				t.Fatalf("attempts = %d, direct I/O disabled = %t, guest resumed = %t", gotAttempts, disabledDirectIO, resumed)
			}
		})
	}
}

func TestSuspendToFileFailureResumesPausedVM(t *testing.T) {
	addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "stop", "migrate-set-capabilities", "migrate-set-parameters", "cont":
			return map[string]any{"return": map[string]any{}}, false
		case "query-status":
			return map[string]any{"return": map[string]any{"running": false, "status": "paused"}}, false
		case "migrate":
			return map[string]any{"error": map[string]any{"class": "GenericError", "desc": "disk full"}}, false
		default:
			return map[string]any{"return": map[string]any{}}, false
		}
	})

	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	err = suspendToFileConn(context.Background(), c, `C:\VMs\mac\suspend.vmstate`, nil, nil)
	if !errors.Is(err, ErrIncompleteSuspend) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected disk full error, got %v", err)
	}
	var sawCont bool
	for _, r := range cmds() {
		if r.Execute == "cont" {
			sawCont = true
		}
		if r.Execute == "quit" {
			t.Fatal("must not quit QEMU when migrate fails")
		}
	}
	if !sawCont {
		t.Fatal("expected cont rollback when migrate fails while paused")
	}
}

func TestResumeFromFileHappyPath(t *testing.T) {
	addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "migrate-set-capabilities", "migrate-set-parameters", "migrate-incoming", "cont":
			return map[string]any{"return": map[string]any{}}, false
		case "query-migrate":
			return map[string]any{"return": map[string]any{"status": "completed", "total-time": 1900}}, false
		default:
			t.Errorf("unexpected QMP command: %s", req.Execute)
			return map[string]any{"return": map[string]any{}}, false
		}
	})

	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	if err := resumeFromFileConn(context.Background(), c, `C:\VMs\mac\suspend.vmstate`, nil); err != nil {
		t.Fatalf("resumeFromFileConn: %v", err)
	}
	got := cmds()
	var names []string
	var sawExitOnErrorFalse, sawBandwidthZero, sawChannels, sawDirectIO bool
	for _, r := range got {
		names = append(names, r.Execute)
		if r.Execute == "migrate-incoming" && strings.Contains(string(r.Arguments), `"exit-on-error":false`) {
			sawExitOnErrorFalse = true
		}
		if r.Execute == "migrate-set-parameters" {
			var params map[string]any
			if err := json.Unmarshal(r.Arguments, &params); err != nil {
				t.Fatalf("unmarshal migrate-set-parameters: %v", err)
			}
			if bw, ok := params["max-bandwidth"].(float64); ok && bw == UnlimitedMigrationBandwidth {
				sawBandwidthZero = true
			}
			if ch, ok := params["multifd-channels"].(float64); ok && int(ch) == DefaultMultifdChannels {
				sawChannels = true
			}
			if _, ok := params["direct-io"]; ok {
				sawDirectIO = true
			}
		}
	}
	want := "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate,cont"
	if strings.Join(names, ",") != want {
		t.Fatalf("commands = %q, want %q", strings.Join(names, ","), want)
	}
	if !sawExitOnErrorFalse {
		t.Fatal("expected migrate-incoming to pass exit-on-error:false")
	}
	if !sawBandwidthZero || !sawChannels {
		t.Fatalf("expected resume max-bandwidth=0 (%t) and multifd-channels=%d (%t)",
			sawBandwidthZero, DefaultMultifdChannels, sawChannels)
	}
	if sawDirectIO {
		t.Fatal("resume must keep direct-io disabled to preserve OS read-ahead")
	}
}

func TestResumeFromFileFailedDoesNotCont(t *testing.T) {
	addr, cmds := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "migrate-set-capabilities", "migrate-set-parameters", "migrate-incoming":
			return map[string]any{"return": map[string]any{}}, false
		case "query-migrate":
			return map[string]any{"return": map[string]any{"status": "failed", "error-desc": "corrupt RVGSNAP1 snapshot"}}, false
		default:
			return map[string]any{"return": map[string]any{}}, false
		}
	})

	c, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	err = resumeFromFileConn(context.Background(), c, `C:\VMs\mac\suspend.vmstate`, nil)
	if err == nil || !strings.Contains(err.Error(), "corrupt RVGSNAP1 snapshot") {
		t.Fatalf("expected corrupt snapshot error, got %v", err)
	}
	for _, r := range cmds() {
		if r.Execute == "cont" {
			t.Fatal("must not issue cont when restore failed")
		}
	}
}

func TestResumeFromFileReconcilesLostContReply(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		name    string
		status  VMStatus
		probe   bool
		timeout bool
		close   bool
		reject  bool
		unknown bool
	}{
		{name: "running", status: VMStatus{Running: true, Status: "running"}, probe: true},
		{name: "running after timeout", status: VMStatus{Running: true, Status: "running"}, probe: true, timeout: true},
		{name: "inmigrate", status: VMStatus{Status: "inmigrate"}, probe: true},
		// Another control client can pause or reset the VM after cont took effect.
		{name: "paused", status: VMStatus{Status: "paused"}, probe: true, unknown: true},
		{name: "prelaunch", status: VMStatus{Status: "prelaunch"}, probe: true, unknown: true},
		{name: "unexpected status", status: VMStatus{Status: "shutdown"}, probe: true, unknown: true},
		{name: "listener gone", close: true, unknown: true},
		{name: "command rejected", reject: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			socket := SocketPath(".")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			recorded := serveMockQMP(t, ln, func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "query-migrate":
					return map[string]any{"return": migrateInfo{Status: "completed"}}, false
				case "cont":
					if tt.close {
						if err := ln.Close(); err != nil {
							t.Error(err)
						}
					}
					if tt.reject {
						return map[string]any{"error": &commandError{Class: "GenericError", Desc: "cont refused"}}, false
					}
					return nil, !tt.timeout
				case "query-status":
					return map[string]any{"return": tt.status}, false
				}
				return map[string]any{"return": struct{}{}}, false
			})
			ctx := t.Context()
			if tt.timeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			err = ResumeFromFile(ctx, socket, "state", nil, nil)
			if (err == nil) != tt.status.Running || errors.Is(err, ErrResumeOutcomeUnknown) != tt.unknown {
				t.Fatalf("resume = %v, want running=%t, unknown=%t", err, tt.status.Running, tt.unknown)
			}
			var rejected *commandError
			if tt.reject && (!errors.As(err, &rejected) || rejected.Desc != "cont refused") {
				t.Fatalf("resume lost rejection: %v", err)
			}
			assertMockQMPCommands(t, recorded(), 1, "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate,cont")
			want := ""
			if tt.probe {
				want = "query-status"
			}
			assertMockQMPCommands(t, recorded(), 2, want)
		})
	}
}

func TestResumeFromFileCanceledBeforeCont(t *testing.T) {
	t.Chdir(t.TempDir())
	addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(req mockQMPReq) (map[string]any, bool) {
		if req.Execute == "query-migrate" {
			return map[string]any{"return": migrateInfo{Status: "completed"}}, false
		}
		return map[string]any{"return": struct{}{}}, false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := ResumeFromFile(ctx, addr, "state", func(MigrateProgress) { cancel() }, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrResumeOutcomeUnknown) {
		t.Fatalf("resume = %v, want cancellation before cont", err)
	}
	assertMockQMPCommands(t, recorded(), 1, "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate")
	assertMockQMPCommands(t, recorded(), 2, "")
}

type cancelOnCommandDeadline struct {
	net.Conn
	cancel   context.CancelFunc
	commands int
}

func (c *cancelOnCommandDeadline) SetDeadline(deadline time.Time) error {
	// Only the initial command deadline counts. The cancellation callback can
	// call SetDeadline concurrently after this wrapper cancels the context.
	if deadline.After(time.Now()) {
		c.commands--
		if c.commands == 0 {
			c.cancel()
		}
	}
	return c.Conn.SetDeadline(deadline)
}

func TestMigrationCommandCanceledAtWriteBoundary(t *testing.T) {
	for _, tt := range []struct {
		command    string
		deadline   int
		want       string
		incomplete bool
	}{
		{command: "stop", deadline: 1},
		{command: "migrate", deadline: 6, want: "stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters", incomplete: true},
		{command: "cont", deadline: 5, want: "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate"},
	} {
		t.Run(tt.command, func(t *testing.T) {
			addr, recorded := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "query-status":
					return map[string]any{"return": VMStatus{Status: "paused"}}, false
				case "query-migrate":
					return map[string]any{"return": migrateInfo{Status: "completed"}}, false
				}
				return map[string]any{"return": struct{}{}}, false
			})
			c, err := Dial(t.Context(), "tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.nc = &cancelOnCommandDeadline{Conn: c.nc, cancel: cancel, commands: tt.deadline}
			if tt.command == "cont" {
				err = resumeFromFileConn(ctx, c, "state", nil)
			} else {
				err = suspendToFileConn(ctx, c, "state.tmp", nil, func(*Conn) error {
					t.Fatal("sealed a snapshot after cancellation")
					return nil
				})
			}
			if !errors.Is(err, context.Canceled) || !isUnsentCommandErr(err) || errors.Is(err, ErrIncompleteSuspend) != tt.incomplete {
				t.Fatalf("%s = %v, want unsent cancellation, incomplete=%t", tt.command, err, tt.incomplete)
			}
			var suspendUnknown *unknownSuspendOutcome
			var resumeUnknown *unknownResumeOutcome
			var rollback *pausedRollbackNeeded
			if errors.As(err, &suspendUnknown) || errors.As(err, &resumeUnknown) || errors.As(err, &rollback) != tt.incomplete {
				t.Fatalf("%s = %v, want known outcome, rollback=%t", tt.command, err, tt.incomplete)
			}
			assertMockQMPCommands(t, recorded(), 1, tt.want)
			assertMockQMPCommands(t, recorded(), 2, "")
		})
	}
}

type failNthWriteConn struct {
	net.Conn
	writes  int
	partial int
	err     error
}

func (c *failNthWriteConn) Write(p []byte) (int, error) {
	c.writes--
	if c.writes == 0 {
		if c.partial > 0 {
			n := min(c.partial, len(p))
			return n, c.err
		}
		return 0, c.err
	}
	return c.Conn.Write(p)
}

func TestMigrationCommandZeroByteWriteFailure(t *testing.T) {
	for _, tt := range []struct {
		command    string
		writeNum   int
		want       string
		incomplete bool
		partial    int
	}{
		{command: "stop", writeNum: 1},
		{command: "migrate", writeNum: 6, want: "stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters", incomplete: true},
		{command: "cont", writeNum: 5, want: "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate"},
		{command: "cont partial", writeNum: 5, want: "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate", partial: 1},
	} {
		t.Run(tt.command, func(t *testing.T) {
			addr, recorded := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "query-status":
					return map[string]any{"return": VMStatus{Status: "paused"}}, false
				case "query-migrate":
					return map[string]any{"return": migrateInfo{Status: "completed"}}, false
				}
				return map[string]any{"return": struct{}{}}, false
			})
			c, err := Dial(t.Context(), "tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.nc = &failNthWriteConn{Conn: c.nc, writes: tt.writeNum, partial: tt.partial, err: os.ErrDeadlineExceeded}
			if strings.HasPrefix(tt.command, "cont") {
				err = resumeFromFileConn(t.Context(), c, "state", nil)
			} else {
				err = suspendToFileConn(t.Context(), c, "state.tmp", nil, func(*Conn) error {
					t.Fatal("sealed a snapshot after write failure")
					return nil
				})
			}
			wantUnsent := tt.partial == 0
			if !errors.Is(err, os.ErrDeadlineExceeded) || isUnsentCommandErr(err) != wantUnsent || errors.Is(err, ErrIncompleteSuspend) != tt.incomplete {
				t.Fatalf("%s = %v, want deadline error unsent=%t incomplete=%t", tt.command, err, wantUnsent, tt.incomplete)
			}
			var suspendUnknown *unknownSuspendOutcome
			var resumeUnknown *unknownResumeOutcome
			var rollback *pausedRollbackNeeded
			wantResumeUnknown := tt.partial > 0
			if errors.As(err, &suspendUnknown) || errors.As(err, &resumeUnknown) != wantResumeUnknown || errors.As(err, &rollback) != tt.incomplete {
				t.Fatalf("%s = %v, want resumeUnknown=%t rollback=%t", tt.command, err, wantResumeUnknown, tt.incomplete)
			}
			assertMockQMPCommands(t, recorded(), 1, tt.want)
			assertMockQMPCommands(t, recorded(), 2, "")
		})
	}
}

func TestSuspendToFileReconcilesLostMigrationReply(t *testing.T) {
	t.Chdir(t.TempDir())
	sealErr := errors.New("seal failed")
	for _, tt := range []struct {
		name       string
		status     string
		vmStatus   string
		cancel     bool
		loseStart  bool
		settling   bool
		rejectCont bool
		failSeal   bool
		wantSeal   bool
		wantFresh  string
		incomplete bool
	}{
		{name: "completed", status: "completed", vmStatus: "postmigrate", wantSeal: true, wantFresh: "query-migrate,query-status,quit"},
		{name: "completed after cancellation", status: "completed", vmStatus: "postmigrate", cancel: true, wantSeal: true, wantFresh: "query-migrate,query-status,quit"},
		{name: "completed but seal fails", status: "completed", vmStatus: "postmigrate", failSeal: true, wantSeal: true, wantFresh: "query-migrate,query-status"},
		{name: "outgoing completion waits for postmigrate", status: "completed", vmStatus: "finish-migrate", loseStart: true, settling: true, wantSeal: true, wantFresh: "query-migrate,query-status,query-migrate,query-status,quit"},
		{name: "old incoming completion while paused", status: "completed", vmStatus: "paused", loseStart: true, wantFresh: "query-migrate,query-status,cont", incomplete: true},
		{name: "old incoming completion while running", status: "completed", vmStatus: "running", loseStart: true, wantFresh: "query-migrate,query-status", incomplete: true},
		{name: "completion without RAM after acknowledged start", status: "completed", vmStatus: "paused", wantFresh: "query-migrate,query-status"},
		{name: "none while paused", status: "none", vmStatus: "paused", wantFresh: "query-migrate,query-status,cont", incomplete: true},
		{name: "none and rollback rejected", status: "none", vmStatus: "paused", rejectCont: true, wantFresh: "query-migrate,query-status,cont", incomplete: true},
		{name: "failed and rollback rejected", status: "failed", vmStatus: "paused", rejectCont: true, wantFresh: "query-migrate,query-status,cont", incomplete: true},
		{name: "empty while paused", vmStatus: "paused", wantFresh: "query-migrate,query-status,cont", incomplete: true},
		{name: "none after migration", status: "none", vmStatus: "postmigrate", wantFresh: "query-migrate,query-status"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sealed := make(chan struct{})
			stopped := false
			freshStatusQueries := 0
			addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(req mockQMPReq) (map[string]any, bool) {
				switch req.Execute {
				case "query-block":
					return mockSuspendMedia(), false
				case "query-status":
					status := tt.vmStatus
					if req.connection == 1 {
						status = "paused"
						if !stopped {
							status = "running"
						}
					} else {
						freshStatusQueries++
						if tt.settling && freshStatusQueries > 1 {
							status = "postmigrate"
						}
					}
					return map[string]any{"return": VMStatus{Running: status == "running", Status: status}}, false
				case "stop":
					stopped = true
				case "migrate":
					if tt.loseStart {
						return nil, true
					}
				case "query-migrate":
					if req.connection == 1 {
						if tt.cancel {
							cancel()
							return nil, false
						}
						return nil, true
					}
					info := map[string]any{"status": tt.status}
					if tt.settling {
						info["ram"] = struct{}{}
					}
					return map[string]any{"return": info}, false
				case "cont":
					if tt.rejectCont {
						return map[string]any{"error": &commandError{Class: "GenericError", Desc: "cont refused on the fresh connection"}}, false
					}
				case "quit":
					select {
					case <-sealed:
					default:
						t.Error("quit arrived before seal completed")
					}
					return nil, true
				}
				return map[string]any{"return": struct{}{}}, false
			})
			vmDir := t.TempDir()
			sealCalls := 0
			err := SuspendToFile(ctx, addr, vmDir, "state.tmp", nil, func(paths []string) error {
				sealCalls++
				if !slices.Equal(paths, []string{filepath.Join(vmDir, "disk.qcow2")}) {
					t.Errorf("seal paths = %v", paths)
				}
				if tt.failSeal {
					return sealErr
				}
				close(sealed)
				return nil
			})
			completed := tt.wantSeal
			if (err == nil) != (completed && !tt.failSeal) || errors.Is(err, ErrIncompleteSuspend) != tt.incomplete || errors.Is(err, sealErr) != tt.failSeal {
				t.Fatalf("suspend = %v, want completed=%t, incomplete=%t, seal failure=%t", err, completed, tt.incomplete, tt.failSeal)
			}
			if sealCalls > 1 || (sealCalls == 1) != completed {
				t.Fatalf("seal calls = %d, want seal=%t", sealCalls, completed)
			}
			var rejected *commandError
			if tt.rejectCont && (!errors.As(err, &rejected) || rejected.Desc != "cont refused on the fresh connection") {
				t.Fatalf("suspend lost rollback rejection: %v", err)
			}
			wantOriginal := "query-block,query-status,stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters,migrate"
			if !tt.loseStart {
				wantOriginal += ",query-migrate"
			}
			assertMockQMPCommands(t, recorded(), 1, wantOriginal)
			assertMockQMPCommands(t, recorded(), 2, tt.wantFresh)
		})
	}
}

func TestSuspendToFileReconnectsForPausedRollback(t *testing.T) {
	t.Chdir(t.TempDir())
	const prefix = "query-block,query-status,"
	for _, tt := range []struct {
		name       string
		failAt     string
		original   string
		timeout    bool
		wasPaused  bool
		incomplete bool
	}{
		{name: "stop disconnected", failAt: "stop", original: "stop"},
		{name: "stop timed out", failAt: "stop", original: "stop", timeout: true},
		{name: "status disconnected", failAt: "query-status", original: "stop,query-status"},
		{name: "status timed out", failAt: "query-status", original: "stop,query-status", timeout: true},
		{name: "originally paused", failAt: "stop", original: "stop", wasPaused: true},
		{name: "configuration disconnected", failAt: "migrate-set-capabilities", original: "stop,query-status,migrate-set-capabilities"},
		{name: "configuration rejected then rollback disconnected", failAt: "cont", original: "stop,query-status,migrate-set-capabilities,query-status,cont"},
		{name: "migration rejected then rollback disconnected", failAt: "cont", original: "stop,query-status,migrate-set-capabilities,migrate-set-parameters,migrate-set-parameters,migrate,query-status,cont", incomplete: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stopped := false
			addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(req mockQMPReq) (map[string]any, bool) {
				if req.connection == 1 {
					if req.Execute == "stop" {
						stopped = true
					}
					if stopped && req.Execute == tt.failAt {
						return nil, !tt.timeout
					}
					if req.Execute == "migrate" || req.Execute == "migrate-set-capabilities" && tt.failAt == "cont" && !tt.incomplete {
						return map[string]any{"error": &commandError{Class: "GenericError", Desc: "cannot save"}}, false
					}
				}
				switch req.Execute {
				case "query-block":
					return mockSuspendMedia(), false
				case "query-status":
					if req.connection == 1 && !stopped && !tt.wasPaused {
						return map[string]any{"return": VMStatus{Running: true, Status: "running"}}, false
					}
					return map[string]any{"return": VMStatus{Status: "paused"}}, false
				}
				return map[string]any{"return": struct{}{}}, false
			})
			ctx := t.Context()
			if tt.timeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			err := SuspendToFile(ctx, addr, t.TempDir(), "state.tmp", nil, func([]string) error {
				t.Fatal("seal called before migration completed")
				return nil
			})
			if err == nil || errors.Is(err, os.ErrDeadlineExceeded) != tt.timeout || errors.Is(err, ErrIncompleteSuspend) != tt.incomplete {
				t.Fatalf("suspend = %v, want timeout=%t, incomplete=%t", err, tt.timeout, tt.incomplete)
			}
			if tt.failAt == "cont" && !strings.Contains(err.Error(), "cannot save") {
				t.Fatalf("suspend lost the original error: %v", err)
			}
			wantFresh := "query-status,cont"
			if tt.wasPaused {
				wantFresh = ""
			}
			assertMockQMPCommands(t, recorded(), 1, prefix+tt.original)
			assertMockQMPCommands(t, recorded(), 2, wantFresh)
		})
	}
}

func TestWaitMigrateDoneCancelsInFlightQuery(t *testing.T) {
	queryReceived := make(chan struct{})
	addr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		if req.Execute != "query-migrate" {
			t.Errorf("unexpected QMP command: %s", req.Execute)
			return nil, true
		}
		close(queryReceived)
		return nil, false
	})
	c, err := Dial(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- waitMigrateDone(ctx, c, nil) }()
	select {
	case <-queryReceived:
	case <-time.After(time.Second):
		t.Fatal("QMP did not receive query-migrate")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("migration wait = %v, want context canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not unblock the QMP read")
	}
	if _, err := c.Query("query-migrate", nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("canceled connection is still usable: %v", err)
	}
}

func mockSuspendMedia() map[string]any {
	return map[string]any{"return": []map[string]any{{"inserted": map[string]any{
		"image": map[string]any{"filename": "disk.qcow2"},
	}}}}
}

func assertMockQMPCommands(t *testing.T, reqs []mockQMPReq, connection int, want string) {
	t.Helper()
	var names []string
	for _, req := range reqs {
		if req.connection == connection {
			names = append(names, req.Execute)
		}
	}
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("connection %d commands = %q, want %q", connection, got, want)
	}
}
