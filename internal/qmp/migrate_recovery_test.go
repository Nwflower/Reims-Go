package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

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
			err = ResumeFromFile(ctx, mockEndpoint(socket), "state", nil, nil)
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

func mockEndpoint(socket string) VMEndpoint {
	return VMEndpoint{Socket: socket, Verify: func(net.Conn) error { return nil }}
}

func TestResumeRejectsReplacedPeerAfterCont(t *testing.T) {
	t.Chdir(t.TempDir())
	addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "query-migrate":
			return map[string]any{"return": migrateInfo{Status: "completed"}}, false
		case "cont":
			return nil, true
		case "query-status":
			return map[string]any{"return": VMStatus{Status: "running", Running: true}}, false
		}
		return map[string]any{"return": struct{}{}}, false
	})
	connections := 0
	target := VMEndpoint{Socket: addr, Verify: func(net.Conn) error {
		connections++
		if connections > 1 {
			return errors.New("different QEMU")
		}
		return nil
	}}
	if err := ResumeFromFile(t.Context(), target, "state", nil, nil); !errors.Is(err, ErrResumeOutcomeUnknown) || connections != 2 {
		t.Fatalf("resume = %v, checks = %d", err, connections)
	}
	assertMockQMPCommands(t, recorded(), 2, "")
}

func TestResumeFromFileCanceledBeforeCont(t *testing.T) {
	t.Chdir(t.TempDir())
	addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(req mockQMPReq) (map[string]any, bool) {
		if req.Execute == "query-status" {
			return map[string]any{"return": VMStatus{Status: "paused"}}, false
		}
		if req.Execute == "query-migrate" {
			return map[string]any{"return": migrateInfo{Status: "completed"}}, false
		}
		return map[string]any{"return": struct{}{}}, false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := ResumeFromFile(ctx, mockEndpoint(addr), "state", func(MigrateProgress) { cancel() }, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrResumeOutcomeUnknown) {
		t.Fatalf("resume = %v, want cancellation before cont", err)
	}
	assertMockQMPCommands(t, recorded(), 1, "migrate-set-capabilities,migrate-set-parameters,migrate-incoming,query-migrate")
	if err := QuitIncomingVM(t.Context(), mockEndpoint(addr), err); err != nil {
		t.Fatal(err)
	}
	assertMockQMPCommands(t, recorded(), 2, "query-status,query-migrate,quit")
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
			err := SuspendToFile(ctx, mockEndpoint(addr), vmDir, "state.tmp", nil, nil, func(paths []string) error {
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
			err := SuspendToFile(ctx, mockEndpoint(addr), t.TempDir(), "state.tmp", nil, nil, func([]string) error {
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
