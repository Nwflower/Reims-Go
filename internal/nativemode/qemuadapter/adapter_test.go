package qemuadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

type fakeQMPServer struct {
	ln           net.Listener
	handshakes   atomic.Int32
	queries      atomic.Int32
	dropQuery    atomic.Int32
	closed       atomic.Int32
	powerdownCnt atomic.Int32
	quitCnt      atomic.Int32
	onPowerdown  func()
	onQuit       func()
}

func startFakeQMPServer(t testing.TB, onPowerdown, onQuit func()) *fakeQMPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake QMP: %v", err)
	}
	s := &fakeQMPServer{ln: ln, onPowerdown: onPowerdown, onQuit: onQuit}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeQMPServer) serve() {
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			return
		}
		// A QMP chardev cannot accept a second client until the first closes.
		func(c net.Conn) {
			defer s.closed.Add(1)
			defer c.Close()
			_, _ = fmt.Fprintln(c, `{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}`)
			sc := bufio.NewScanner(c)
			for sc.Scan() {
				var req struct {
					Execute string `json:"execute"`
				}
				if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
					continue
				}
				switch req.Execute {
				case "qmp_capabilities":
					s.handshakes.Add(1)
					_, _ = fmt.Fprintln(c, `{"return":{}}`)
				case "query-status":
					if s.queries.Add(1) == s.dropQuery.Load() {
						return
					}
					_, _ = fmt.Fprintln(c, `{"return":{"running":true,"status":"running"}}`)
				case "system_powerdown":
					s.powerdownCnt.Add(1)
					_, _ = fmt.Fprintln(c, `{"return":{}}`)
					if s.onPowerdown != nil {
						go s.onPowerdown()
					}
				case "quit":
					s.quitCnt.Add(1)
					_, _ = fmt.Fprintln(c, `{"return":{}}`)
					if s.onQuit != nil {
						go s.onQuit()
					}
				default:
					_, _ = fmt.Fprintln(c, `{"return":{}}`)
				}
			}
		}(nc)
	}
}

type fakeQEMUProc struct {
	pid      int
	exitCh   chan struct{}
	exitOnce sync.Once
	code     int
	err      error
}

func (p *fakeQEMUProc) PID() int               { return p.pid }
func (p *fakeQEMUProc) CreateTime100ns() int64 { return int64(p.pid) * 100 }
func (p *fakeQEMUProc) Wait() (int, error) {
	<-p.exitCh
	return p.code, p.err
}
func (p *fakeQEMUProc) Kill() error {
	p.finish(1, errors.New("killed"))
	return nil
}
func (p *fakeQEMUProc) finish(code int, err error) {
	p.exitOnce.Do(func() {
		p.code = code
		p.err = err
		close(p.exitCh)
	})
}

type funcLauncher func(context.Context, string, []string, string) (Process, error)

func (f funcLauncher) Launch(ctx context.Context, exe string, args []string, dir string) (Process, error) {
	return f(ctx, exe, args, dir)
}

type stubQEMUHost struct {
	restores atomic.Int32
}

func (*stubQEMUHost) CheckNoRunningVMs(context.Context) error                    { return nil }
func (*stubQEMUHost) CheckIndependentSurvival(context.Context) error             { return nil }
func (*stubQEMUHost) ArmWatchdogAndBroker(context.Context) error                 { return nil }
func (*stubQEMUHost) DetachWailsAndWaitExit(context.Context) error               { return nil }
func (*stubQEMUHost) ReclaimHost(context.Context, *journal.SessionJournal) error { return nil }
func (*stubQEMUHost) ApplyBestEffortTuning(context.Context, uint32, *journal.SessionJournal) error {
	return nil
}
func (*stubQEMUHost) SampleBudget(context.Context) budget.Result {
	return budget.Result{Status: budget.StatusOK, SafeGuestRAMMiB: 10000, RequestedGuestRAM: 4096}
}
func (h *stubQEMUHost) RestoreDesktopFirst(bool) error { h.restores.Add(1); return nil }
func (*stubQEMUHost) RestoreReclaimedHost(context.Context, *journal.SessionJournal, bool) error {
	return nil
}
func (*stubQEMUHost) RelaunchWails(context.Context) error { return nil }

type cbOverlay struct {
	onUpdate func(overlay.CardState)
}

func (o *cbOverlay) UpdateSync(st overlay.CardState) error {
	if o.onUpdate != nil {
		o.onUpdate(st)
	}
	return nil
}

func reserveFreeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free tcp addr: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func startFakeQMPServerAt(t *testing.T, addr string, onPowerdown, onQuit func()) *fakeQMPServer {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen fake QMP at %s: %v", addr, err)
	}
	s := &fakeQMPServer{ln: ln, onPowerdown: onPowerdown, onQuit: onQuit}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func TestShutdownSharesSingleClientQMPDuringFirstFrame(t *testing.T) {
	addr := reserveFreeTCPAddr(t)
	proc := &fakeQEMUProc{pid: 8888, exitCh: make(chan struct{})}
	defer proc.finish(1, nil)
	powerdown := make(chan struct{})
	probing := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var srv *fakeQMPServer
	var verified atomic.Int32
	a := New(Config{
		Args: []string{"-machine", "q35"}, QMPNetwork: "tcp", QMPAddress: addr,
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			srv = startFakeQMPServerAt(t, addr, func() { close(powerdown) }, func() { proc.finish(0, nil) })
			return proc, nil
		}),
		VerifyQMPPeer: func(net.Conn) error { verified.Add(1); return nil },
		ProbeHostWindow: func(uint32) (uint64, bool, bool) {
			close(probing)
			<-release // Neither command nor process-exit cleanup may wait on this probe.
			return 0, false, false
		},
	})
	defer a.Close()
	info, err := a.Launch(t.Context(), supervisor.LaunchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	srv.waitClosed(t, 1) // readiness uses its own short-lived connection
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	frameDone := make(chan error, 1)
	go func() {
		_, err := a.WaitFirstFrame(ctx, info.SessionGen)
		frameDone <- err
	}()
	select {
	case <-probing:
	case <-ctx.Done():
		t.Fatal("first frame never reached host probe")
	}
	graceful := make(chan error, 1)
	go func() {
		out, err := a.RequestGracefulShutdown(ctx, info.SessionGen)
		if out != supervisor.GracefulSentAck {
			err = fmt.Errorf("powerdown outcome=%v err=%v", out, err)
		}
		graceful <- err
	}()
	select {
	case <-powerdown:
	case <-ctx.Done():
		t.Fatal("system_powerdown stalled behind first frame")
	}
	forced := make(chan error, 1)
	go func() { forced <- a.ForceStop(ctx, info.SessionGen) }()
	for _, done := range []chan error{forced, graceful} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("shutdown stalled behind first frame or ACPI exit wait")
		}
	}
	srv.waitClosed(t, 2)
	a.current.qmpMu.Lock()
	cleared := a.current.qmpConn == nil
	a.current.qmpMu.Unlock()
	if !cleared {
		t.Fatal("process exit retained the QMP connection")
	}
	if verified.Load() != 2 || srv.handshakes.Load() != 2 || srv.queries.Load() != 2 ||
		srv.powerdownCnt.Load() != 1 || srv.quitCnt.Load() != 1 {
		t.Fatalf("verified=%d handshakes=%d queries=%d powerdowns=%d quits=%d",
			verified.Load(), srv.handshakes.Load(), srv.queries.Load(), srv.powerdownCnt.Load(), srv.quitCnt.Load())
	}
	unblock()
	if err := <-frameDone; !errors.Is(err, firstframe.ErrDisconnected) {
		t.Fatalf("first frame after shutdown: %v", err)
	}
}

func TestQEMUAdapterE2EHeuristicFirstFrameSingleShotPowerdownAndHotkeyGuard(t *testing.T) {
	// 1. Fullscreen without registered host hotkey MUST fail closed!
	noHK := New(Config{
		Args:                 []string{"-machine", "q35"},
		QMPNetwork:           "tcp",
		QMPAddress:           "127.0.0.1:1",
		RequireFullscreen:    true,
		HasHostHotkeyChannel: false,
	})
	if _, err := noHK.Launch(context.Background(), supervisor.LaunchRequest{}); !errors.Is(err, ErrNoExitHotkeyChannel) {
		t.Fatalf("fullscreen without host hotkey = %v, want ErrNoExitHotkeyChannel", err)
	}

	// 2. Complete Supervisor.Run E2E over live loopback QMP server bound ONLY after Launch!
	var alive atomic.Bool
	alive.Store(true)
	proc := &fakeQEMUProc{pid: 8888, exitCh: make(chan struct{})}
	qmpAddr := reserveFreeTCPAddr(t)
	var qmpSrv *fakeQMPServer
	var launchedArgs []string

	events := make(chan supervisor.PromptEvent, 16)
	adapter := New(Config{
		Args:                 []string{"-machine", "q35", "-m", "4096"},
		QMPNetwork:           "tcp",
		QMPAddress:           qmpAddr,
		RequireFullscreen:    true,
		HasHostHotkeyChannel: true,
		ACPIShutdownTimeout:  2 * time.Second,
		Launcher: funcLauncher(func(_ context.Context, _ string, args []string, _ string) (Process, error) {
			launchedArgs = append([]string(nil), args...)
			qmpSrv = startFakeQMPServerAt(t, qmpAddr, func() {
				alive.Store(false)
				proc.finish(0, nil)
			}, nil)
			return proc, nil
		}),
		PromptSink:           events,
		ProbeHostWindow:      func(uint32) (uint64, bool, bool) { return 0xBEEF, true, true },
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) { return alive.Load(), nil },
	})
	defer adapter.Close()

	var sentHK, sentStop atomic.Bool
	ovl := &cbOverlay{
		onUpdate: func(st overlay.CardState) {
			switch st.Mode {
			case overlay.ModeHidden:
				if sentHK.CompareAndSwap(false, true) {
					go func() {
						events <- supervisor.PromptEvent{
							Kind:       "hotkey",
							SessionGen: st.SessionGen,
							Hotkey:     "Ctrl+Shift+F12",
							Channel:    overlay.ChannelRegisterHotKey,
						}
					}()
				}
			case overlay.ModeExitPrompt:
				if sentStop.CompareAndSwap(false, true) {
					go func() {
						events <- supervisor.PromptEvent{
							Kind:       "action",
							SessionGen: st.SessionGen,
							Action:     overlay.ActionShutdown,
						}
					}()
				}
			}
		},
	}

	hostOps := &stubQEMUHost{}
	sup := supervisor.New(supervisor.Config{
		VMName:  "macos-qemu",
		Store:   journal.NewStore(t.TempDir()),
		Runtime: adapter,
		Host:    hostOps,
		Overlay: ovl,
		Events:  events,
	})
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("QEMU E2E failed: %v", err)
	}
	wantQMP := fmt.Sprintf("tcp:%s,server=on,wait=off", qmpAddr)
	foundQMP := false
	for i := 0; i+1 < len(launchedArgs); i++ {
		if launchedArgs[i] == "-qmp" && launchedArgs[i+1] == wantQMP {
			foundQMP = true
		}
	}
	if !foundQMP {
		t.Fatalf("launched QEMU args missing bound -qmp %q: %v", wantQMP, launchedArgs)
	}
	if sup.State() != journal.StateCompleted || qmpSrv.powerdownCnt.Load() != 1 || qmpSrv.quitCnt.Load() != 0 || hostOps.restores.Load() != 1 {
		t.Fatalf("unexpected QEMU E2E state=%q powerdown=%d quit=%d restores=%d",
			sup.State(), qmpSrv.powerdownCnt.Load(), qmpSrv.quitCnt.Load(), hostOps.restores.Load())
	}
}

func TestQEMUAdapterFaultInjection(t *testing.T) {
	// 1. Empty Args, mismatched -qmp, and duplicate -qmp MUST fail closed (P0-2).
	emptyA := New(Config{QMPNetwork: "tcp", QMPAddress: "127.0.0.1:1"})
	if _, err := emptyA.Launch(context.Background(), supervisor.LaunchRequest{}); !errors.Is(err, ErrEmptyQEMUArgs) {
		t.Fatalf("empty args = %v, want ErrEmptyQEMUArgs", err)
	}
	if _, err := BuildLaunchArgs([]string{"-machine", "q35", "-qmp", "unix:/tmp/evil-127.0.0.1:1.sock"}, "tcp", "127.0.0.1:1"); err == nil {
		t.Fatal("substring-only -qmp mismatch must be rejected")
	}
	if _, err := BuildLaunchArgs([]string{"-qmp", "tcp:127.0.0.1:1", "-qmp", "tcp:127.0.0.1:1"}, "tcp", "127.0.0.1:1"); err == nil {
		t.Fatal("duplicate -qmp arguments must be rejected")
	}

	// 1b. QMP peer verifier rejection MUST block handshake before commands run (P0-2).
	peerAddr := reserveFreeTCPAddr(t)
	peerProc := &fakeQEMUProc{pid: 9000, exitCh: make(chan struct{})}
	var peerCalls atomic.Int32
	peerRejectA := New(Config{
		Args:         []string{"-machine", "q35"},
		QMPNetwork:   "tcp",
		QMPAddress:   peerAddr,
		ReadyTimeout: 200 * time.Millisecond,
		VerifyQMPPeer: func(net.Conn) error {
			peerCalls.Add(1)
			return errors.New("untrusted peer PID")
		},
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			startFakeQMPServerAt(t, peerAddr, nil, nil)
			return peerProc, nil
		}),
	})
	if _, err := peerRejectA.Launch(context.Background(), supervisor.LaunchRequest{}); err == nil || peerCalls.Load() == 0 {
		t.Fatalf("peer rejection = (%v, calls=%d), want rejection error and peerCalls > 0", err, peerCalls.Load())
	}
	_ = peerRejectA.AbortUnready(context.Background())

	// 2. Pre-existing QMP listener MUST be rejected to prevent hijacking old QEMU (P0-2).
	existingSrv := startFakeQMPServer(t, nil, nil)
	hijackA := New(Config{
		Args:       []string{"-machine", "q35"},
		QMPNetwork: "tcp",
		QMPAddress: existingSrv.ln.Addr().String(),
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			t.Fatal("launcher must not be called when QMP endpoint is already in use")
			return nil, nil
		}),
	})
	if _, err := hijackA.Launch(context.Background(), supervisor.LaunchRequest{}); !errors.Is(err, ErrQMPEndpointAlreadyInUse) {
		t.Fatalf("pre-existing listener = %v, want ErrQMPEndpointAlreadyInUse", err)
	}

	// 3. QEMU exits early before QMP ready -> returns ProcessSpawned=true + error.
	earlyAddr := reserveFreeTCPAddr(t)
	earlyProc := &fakeQEMUProc{pid: 9001, exitCh: make(chan struct{})}
	earlyA := New(Config{
		Args:         []string{"-machine", "q35"},
		QMPNetwork:   "tcp",
		QMPAddress:   earlyAddr,
		ReadyTimeout: 500 * time.Millisecond,
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			go func() {
				time.Sleep(20 * time.Millisecond)
				earlyProc.finish(1, errors.New("boom"))
			}()
			return earlyProc, nil
		}),
	})
	info, err := earlyA.Launch(context.Background(), supervisor.LaunchRequest{})
	if err == nil || !info.ProcessSpawned || info.SessionGen == 0 {
		t.Fatalf("early exit = (%+v, %v), want ProcessSpawned=true + error", info, err)
	}

	// 4. Handshake timeout -> returns ProcessSpawned=true + timeout error.
	toAddr := reserveFreeTCPAddr(t)
	toProc := &fakeQEMUProc{pid: 9002, exitCh: make(chan struct{})}
	toA := New(Config{
		Args:         []string{"-machine", "q35"},
		QMPNetwork:   "tcp",
		QMPAddress:   toAddr,
		ReadyTimeout: 120 * time.Millisecond,
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			return toProc, nil
		}),
	})
	failed := errors.New("cannot save spawn")
	if _, err := toA.Launch(t.Context(), supervisor.LaunchRequest{OnSpawned: func(pid uint32, ct int64) error {
		if pid != 9002 || ct <= 0 {
			t.Fatal("bad identity")
		}
		return failed
	}}); !errors.Is(err, failed) || toProc.err == nil {
		t.Fatal("unready QEMU not reaped", err)
	}
	toProc = &fakeQEMUProc{pid: 9002, exitCh: make(chan struct{})}
	infoTO, errTO := toA.Launch(context.Background(), supervisor.LaunchRequest{})
	if errTO == nil || !infoTO.ProcessSpawned {
		t.Fatalf("ready timeout = (%+v, %v), want ProcessSpawned=true + error", infoTO, errTO)
	}
	_ = toA.AbortUnready(context.Background())

	// 5. ACPI write-then-disconnect => GracefulIndeterminate (no second powerdown!),
	//    Suspend transport error => ErrSuspendIndeterminate,
	//    ForceStop + OS-alive => VerifyStopped=false & WaitExit ErrVMMExitUnconfirmed!
	var dropPowerdown atomic.Bool
	dropPowerdown.Store(true)
	var pdCalls atomic.Int32
	faultAddr := reserveFreeTCPAddr(t)
	faultProc := &fakeQEMUProc{pid: 9003, exitCh: make(chan struct{})}
	var osAlive atomic.Bool
	osAlive.Store(true)
	var ln net.Listener
	faultA := New(Config{
		Args:                 []string{"-machine", "q35"},
		QMPNetwork:           "tcp",
		QMPAddress:           faultAddr,
		SuspendSupported:     true,
		VMStatePath:          t.TempDir() + "/vm.state",
		SealSnapshot:         func([]string) error { return nil },
		ACPIShutdownTimeout:  150 * time.Millisecond,
		ForceShutdownTimeout: 150 * time.Millisecond,
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			var lErr error
			ln, lErr = net.Listen("tcp", faultAddr)
			if lErr != nil {
				return nil, lErr
			}
			t.Cleanup(func() { _ = ln.Close() })
			go func() {
				for {
					c, aErr := ln.Accept()
					if aErr != nil {
						return
					}
					go func(nc net.Conn) {
						defer nc.Close()
						_, _ = fmt.Fprintln(nc, `{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}`)
						sc := bufio.NewScanner(nc)
						for sc.Scan() {
							var req struct {
								Execute string `json:"execute"`
							}
							if json.Unmarshal(sc.Bytes(), &req) != nil {
								continue
							}
							switch req.Execute {
							case "qmp_capabilities":
								_, _ = fmt.Fprintln(nc, `{"return":{}}`)
							case "query-status":
								_, _ = fmt.Fprintln(nc, `{"return":{"running":true,"status":"running"}}`)
							case "system_powerdown":
								pdCalls.Add(1)
								if dropPowerdown.Load() {
									// Drop connection mid-reply to simulate transport disconnect after write!
									return
								}
								_, _ = fmt.Fprintln(nc, `{"return":{}}`)
							case "quit":
								// Do not reply / let Kill terminate
								return
							default:
								return
							}
						}
					}(c)
				}
			}()
			return faultProc, nil
		}),
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) { return osAlive.Load(), nil },
	})
	defer faultA.Close()

	lInfo, err := faultA.Launch(context.Background(), supervisor.LaunchRequest{})
	if err != nil {
		t.Fatalf("faultA Launch: %v", err)
	}
	outcome, err := faultA.RequestGracefulShutdown(context.Background(), lInfo.SessionGen)
	if outcome != supervisor.GracefulIndeterminate || err == nil {
		t.Fatalf("write-then-drop ACPI = (%q, %v), want GracefulIndeterminate + timeout", outcome, err)
	}
	// Second RequestGracefulShutdown MUST NOT re-send system_powerdown!
	_, _ = faultA.RequestGracefulShutdown(context.Background(), lInfo.SessionGen)
	if pdCalls.Load() != 1 {
		t.Fatalf("system_powerdown sent %d times, want strictly 1", pdCalls.Load())
	}

	// Suspend on TCP must fail cleanly, while real Unix socket QMP failure maps to ErrSuspendIndeterminate (P2).
	if sErr := faultA.Suspend(context.Background(), lInfo.SessionGen, false); sErr == nil || errors.Is(sErr, supervisor.ErrSuspendIndeterminate) {
		t.Fatalf("Suspend on TCP = %v, want explicit unix-socket requirement error", sErr)
	}
	unixDir := t.TempDir()
	unixSock := filepath.Join(socketdir.New(t), "qmp-suspend.sock")
	unixDisk := filepath.Join(unixDir, "disk.qcow2")
	unixProc := &fakeQEMUProc{pid: os.Getpid(), exitCh: make(chan struct{})}
	var reachedMigrate atomic.Bool
	var unixPaused atomic.Bool
	unixA := New(Config{
		Args:             []string{"-machine", "q35"},
		QMPNetwork:       "unix",
		QMPAddress:       unixSock,
		SuspendSupported: true,
		VMDir:            unixDir,
		VMStatePath:      filepath.Join(unixDir, "vm.state"),
		SealSnapshot:     func([]string) error { return nil },
		Launcher: funcLauncher(func(context.Context, string, []string, string) (Process, error) {
			uLn, uErr := net.Listen("unix", unixSock)
			if uErr != nil {
				return nil, uErr
			}
			t.Cleanup(func() { _ = uLn.Close() })
			go func() {
				for {
					c, aErr := uLn.Accept()
					if aErr != nil {
						return
					}
					go func(nc net.Conn) {
						defer nc.Close()
						_, _ = fmt.Fprintln(nc, `{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}`)
						sc := bufio.NewScanner(nc)
						for sc.Scan() {
							var req struct {
								Execute string `json:"execute"`
							}
							if json.Unmarshal(sc.Bytes(), &req) != nil {
								continue
							}
							switch req.Execute {
							case "qmp_capabilities", "migrate-set-capabilities", "migrate-set-parameters":
								_, _ = fmt.Fprintln(nc, `{"return":{}}`)
							case "stop":
								unixPaused.Store(true)
								_, _ = fmt.Fprintln(nc, `{"return":{}}`)
							case "query-status":
								if unixPaused.Load() {
									_, _ = fmt.Fprintln(nc, `{"return":{"running":false,"status":"paused"}}`)
								} else {
									_, _ = fmt.Fprintln(nc, `{"return":{"running":true,"status":"running"}}`)
								}
							case "query-block":
								resp, _ := json.Marshal(map[string]any{
									"return": []map[string]any{
										{"device": "disk0", "inserted": map[string]any{"image": map[string]any{"filename": unixDisk}}},
									},
								})
								_, _ = fmt.Fprintln(nc, string(resp))
							case "migrate":
								reachedMigrate.Store(true)
								// Drop both active QMP conn and listener during migrate so reconnect cannot reconcile outcome!
								_ = uLn.Close()
								return
							default:
								_, _ = fmt.Fprintln(nc, `{"return":{}}`)
							}
						}
					}(c)
				}
			}()
			return unixProc, nil
		}),
	})
	defer unixA.Close()
	uInfo, uErr := unixA.Launch(context.Background(), supervisor.LaunchRequest{})
	if uErr != nil {
		t.Fatalf("unixA Launch: %v", uErr)
	}
	if sErr := unixA.Suspend(context.Background(), uInfo.SessionGen, false); !errors.Is(sErr, supervisor.ErrSuspendIndeterminate) {
		t.Fatalf("Suspend over real unix socket failure = %v, want ErrSuspendIndeterminate", sErr)
	}
	if !reachedMigrate.Load() {
		t.Fatal("unix Suspend fault test did not reach QMP migrate command")
	}
	_ = unixA.AbortUnready(context.Background())

	// ForceStop terminates proc, but OS still claims alive => VerifyStopped=false & WaitExit fails closed!
	if err := faultA.ForceStop(context.Background(), lInfo.SessionGen); err != nil {
		t.Fatalf("ForceStop: %v", err)
	}
	stopped, err := faultA.VerifyStopped(context.Background(), lInfo.SessionGen)
	if err != nil || stopped {
		t.Fatalf("VerifyStopped(osAlive=true) = (%v, %v), want (false, nil)", stopped, err)
	}
	if _, err := faultA.WaitExit(context.Background(), lInfo.SessionGen); !errors.Is(err, supervisor.ErrVMMExitUnconfirmed) {
		t.Fatalf("WaitExit(osAlive=true) = %v, want ErrVMMExitUnconfirmed", err)
	}
	// Once OS confirms dead, VerifyStopped returns true.
	osAlive.Store(false)
	stopped, err = faultA.VerifyStopped(context.Background(), lInfo.SessionGen)
	if err != nil || !stopped {
		t.Fatalf("VerifyStopped(osAlive=false) = (%v, %v), want (true, nil)", stopped, err)
	}
}
