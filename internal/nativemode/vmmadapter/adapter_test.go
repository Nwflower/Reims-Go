package vmmadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func loadTestCorpus(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "v1_5_events.jsonl"))
	if err != nil {
		t.Fatalf("open corpus: %v", err)
	}
	defer f.Close()
	hdr, entries, err := ParseCorpus(f)
	if err != nil {
		t.Fatalf("ParseCorpus: %v", err)
	}
	if hdr.Schema != CorpusSchemaVersion || len(entries) < 12 {
		t.Fatalf("unexpected corpus header=%+v entries=%d", hdr, len(entries))
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.Case] = string(e.Line)
	}
	return out
}

type scriptedVMMProc struct {
	t          *testing.T
	pid        int
	stdinR     *io.PipeReader
	stdinW     *io.PipeWriter
	stdoutR    *io.PipeReader
	stdoutW    *io.PipeWriter
	stderrR    *io.PipeReader
	stderrW    *io.PipeWriter
	exitCh     chan struct{}
	exitOnce   sync.Once
	exitCode   int
	exitErr    error
	waitCalls  atomic.Int32
	acpiCount  atomic.Int32
	forceCount atomic.Int32
	displayRes string
	helloCaps  []string
	onACPI     func(p *scriptedVMMProc)
	onForce    func(p *scriptedVMMProc)
}

func newScriptedVMMProc(t *testing.T, pid int, helloCaps []string, displayRes string) *scriptedVMMProc {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &scriptedVMMProc{
		t:          t,
		pid:        pid,
		stdinR:     inR,
		stdinW:     inW,
		stdoutR:    outR,
		stdoutW:    outW,
		stderrR:    errR,
		stderrW:    errW,
		exitCh:     make(chan struct{}),
		displayRes: displayRes,
		helloCaps:  helloCaps,
	}
	go p.serveRPC()
	return p
}

func (p *scriptedVMMProc) emitLine(line string) {
	_, _ = io.WriteString(p.stdoutW, strings.TrimSpace(line)+"\n")
}

func (p *scriptedVMMProc) finish(code int, err error) {
	p.exitOnce.Do(func() {
		p.exitCode = code
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinR.Close()
		close(p.exitCh)
	})
}

func (p *scriptedVMMProc) serveRPC() {
	sc := bufio.NewScanner(p.stdinR)
	for sc.Scan() {
		var req struct {
			ID     uint64         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "hello":
			res, _ := json.Marshal(map[string]any{
				"id": req.ID,
				"result": map[string]any{
					"protocol":     1,
					"pid":          p.pid,
					"version":      "0.4.0-dev",
					"capabilities": p.helloCaps,
				},
			})
			p.emitLine(string(res))
		case "display.info":
			var result map[string]any
			if p.displayRes != "" {
				var full struct {
					Result map[string]any `json:"result"`
				}
				_ = json.Unmarshal([]byte(p.displayRes), &full)
				result = full.Result
			}
			if result == nil {
				result = map[string]any{
					"width": 1920, "height": 1080, "active": true,
					"frame_count": 1, "window_created": true,
					"fullscreen": true, "hwnd": 197124, "window_gen": 1,
				}
			}
			res, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			p.emitLine(string(res))
		case "shutdown":
			mode, _ := req.Params["mode"].(string)
			res, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"mode": mode, "ok": true}})
			p.emitLine(string(res))
			if mode == "acpi" {
				p.acpiCount.Add(1)
				if p.onACPI != nil {
					go p.onACPI(p)
				}
			} else if mode == "force" {
				p.forceCount.Add(1)
				if p.onForce != nil {
					go p.onForce(p)
				}
			}
		}
	}
}

func (p *scriptedVMMProc) Stdin() io.WriteCloser  { return p.stdinW }
func (p *scriptedVMMProc) Stdout() io.ReadCloser  { return p.stdoutR }
func (p *scriptedVMMProc) Stderr() io.ReadCloser  { return p.stderrR }
func (p *scriptedVMMProc) PID() int               { return p.pid }
func (p *scriptedVMMProc) CreateTime100ns() int64 { return int64(p.pid) * 100 }

// Wait enforces single-waiter semantics (P1-1, P2-3): duplicate Wait() calls
// immediately fail the test!
func (p *scriptedVMMProc) Wait() (int, error) {
	if n := p.waitCalls.Add(1); n > 1 {
		p.t.Errorf("duplicate Process.Wait() call #%d on pid=%d", n, p.pid)
	}
	<-p.exitCh
	return p.exitCode, p.exitErr
}
func (p *scriptedVMMProc) Kill() error {
	p.finish(1, errors.New("killed"))
	return nil
}

type scriptedLauncher struct {
	mu       sync.Mutex
	onLaunch func(attempt int, exe string, args []string) (vmmproto.Process, error)
	attempts int
	allArgs  [][]string
}

func (l *scriptedLauncher) Launch(_ context.Context, exe string, args []string) (vmmproto.Process, error) {
	l.mu.Lock()
	l.attempts++
	attempt := l.attempts
	l.allArgs = append(l.allArgs, append([]string(nil), args...))
	fn := l.onLaunch
	l.mu.Unlock()
	return fn(attempt, exe, args)
}

type stubHost struct {
	restoreCount atomic.Int32
}

func (*stubHost) CheckNoRunningVMs(context.Context) error                    { return nil }
func (*stubHost) CheckIndependentSurvival(context.Context) error             { return nil }
func (*stubHost) ArmWatchdogAndBroker(context.Context) error                 { return nil }
func (*stubHost) DetachWailsAndWaitExit(context.Context) error               { return nil }
func (*stubHost) ReclaimHost(context.Context, *journal.SessionJournal) error { return nil }
func (*stubHost) ApplyBestEffortTuning(context.Context, uint32, *journal.SessionJournal) error {
	return nil
}
func (*stubHost) SampleBudget(context.Context) budget.Result {
	return budget.Result{Status: budget.StatusOK, SafeGuestRAMMiB: 10000, RequestedGuestRAM: 2048}
}
func (h *stubHost) RestoreDesktopFirst(bool) error {
	h.restoreCount.Add(1)
	return nil
}
func (*stubHost) RestoreReclaimedHost(context.Context, *journal.SessionJournal, bool) error {
	return nil
}
func (*stubHost) RelaunchWails(context.Context) error { return nil }

type recordingOverlay struct {
	mu       sync.Mutex
	modes    []overlay.Mode
	onUpdate func(overlay.CardState)
}

func (o *recordingOverlay) UpdateSync(st overlay.CardState) error {
	o.mu.Lock()
	o.modes = append(o.modes, st.Mode)
	cb := o.onUpdate
	o.mu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

func testVMConfig() vmmproto.VMConfig {
	return vmmproto.VMConfig{
		Schema:    1,
		Name:      "e2e-ubuntu",
		CPUs:      2,
		MemoryMiB: 2048,
		Boot:      vmmproto.BootConfig{Kernel: "/boot/vmlinuz"},
		Display:   &vmmproto.DisplayConfig{Enabled: true, Width: 1920, Height: 1080, Window: true},
	}
}

func TestE2EWindowsNativeModeHappyPathWithV15Corpus(t *testing.T) {
	corpus := loadTestCorpus(t)
	events := make(chan supervisor.PromptEvent, 32)
	var alive atomic.Bool
	alive.Store(true)

	var proc *scriptedVMMProc
	launcher := &scriptedLauncher{
		onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
			proc = newScriptedVMMProc(
				t,
				21768,
				[]string{"display.first_frame", "display.window_state", "input.hotkey", "vm.load_state"},
				"",
			)
			proc.onACPI = func(p *scriptedVMMProc) {
				p.emitLine(corpus["state_stopped_shutdown"])
				alive.Store(false)
				p.finish(0, nil)
			}
			go func() {
				proc.emitLine(corpus["ready_v1"])
				time.Sleep(15 * time.Millisecond)
				proc.emitLine(corpus["window_state_gen1_created"])
				proc.emitLine(corpus["first_frame_gen1_verified"])
			}()
			return proc, nil
		},
	}

	fullCaps := BinaryCapabilities{
		NativeFullscreen: true,
		ExitHotkey:       true,
		LoadState:        true,
		SaveStateOnExit:  true,
		PrefaultLimitMiB: true,
	}
	adapter := New(Config{
		VMConfig:            testVMConfig(),
		VMDir:               t.TempDir(),
		Launcher:            launcher,
		BinaryCaps:          &fullCaps,
		ACPIShutdownTimeout: 2 * time.Second,
		NativeOpts: NativeLaunchOptions{
			NativeFullscreen: true,
			ExitHotkey:       "Ctrl+Shift+F12",
			PrefaultLimitMiB: 512,
		},
		PromptSink: events,
		ProbeHostWindow: func(uint32) (uint64, bool, bool) {
			return 197124, true, true
		},
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) {
			return alive.Load(), nil
		},
	})
	defer adapter.Close()

	ovl := &recordingOverlay{}
	var sentShutdown atomic.Bool
	ovl.onUpdate = func(st overlay.CardState) {
		switch st.Mode {
		case overlay.ModeHidden:
			if proc != nil && !sentShutdown.Load() {
				go proc.emitLine(corpus["input_hotkey_exit_prompt"])
			}
		case overlay.ModeExitPrompt:
			// P0-1 & P1-4: Both Persistent Suspend and Park MUST be honestly disabled!
			if len(st.Buttons) != 2 || st.Buttons[0].Action != overlay.ActionShutdown || st.Buttons[1].Action != overlay.ActionCancel {
				t.Errorf("suspend/park button must be omitted until full protocol is wired: %+v", st.Buttons)
			}
			if sentShutdown.CompareAndSwap(false, true) {
				go func() {
					events <- supervisor.PromptEvent{Kind: "action", SessionGen: st.SessionGen, Action: overlay.ActionShutdown}
				}()
			}
		}
	}

	store := journal.NewStore(t.TempDir())
	hostOps := &stubHost{}
	sup := supervisor.New(supervisor.Config{
		VMName:  "e2e-ubuntu",
		Store:   store,
		Runtime: adapter,
		Host:    hostOps,
		Overlay: ovl,
		Events:  events,
	})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("E2E happy path failed: %v", err)
	}
	if sup.State() != journal.StateCompleted {
		t.Fatalf("final state = %q, want completed", sup.State())
	}
	if proc.acpiCount.Load() != 1 || proc.forceCount.Load() != 0 {
		t.Fatalf("shutdown counts acpi=%d force=%d, want 1/0", proc.acpiCount.Load(), proc.forceCount.Load())
	}
	if hostOps.restoreCount.Load() != 1 {
		t.Fatalf("RestoreDesktopFirst count = %d, want 1", hostOps.restoreCount.Load())
	}
	argsJoined := strings.Join(adapter.LastLaunchArgs(), " ")
	for _, flag := range []string{"--native-fullscreen", "--exit-hotkey Ctrl+Shift+F12", "--prefault-limit-mib 512"} {
		if !strings.Contains(argsJoined, flag) {
			t.Fatalf("missing v1.5 flag %q in args: %s", flag, argsJoined)
		}
	}
	j, exists, err := store.Load()
	if err != nil || !exists || j.State != journal.StateCompleted {
		t.Fatalf("persisted journal = (%+v, exists=%v, err=%v), want completed", j, exists, err)
	}
}

func TestE2EStaleWindowGenRebuildAndStaleSessionGenRejection(t *testing.T) {
	corpus := loadTestCorpus(t)
	events := make(chan supervisor.PromptEvent, 32)
	var alive atomic.Bool
	alive.Store(true)

	var proc *scriptedVMMProc
	launcher := &scriptedLauncher{
		onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
			proc = newScriptedVMMProc(
				t,
				5151,
				[]string{"display.first_frame", "display.window_state", "input.hotkey"},
				corpus["display_info_gen2"],
			)
			proc.onForce = func(p *scriptedVMMProc) {
				alive.Store(false)
				p.finish(1, nil)
			}
			go func() {
				proc.emitLine(corpus["ready_v1"])
				time.Sleep(10 * time.Millisecond)
				proc.emitLine(corpus["window_state_gen1_created"])
				proc.emitLine(corpus["window_state_gen1_destroyed"])
				proc.emitLine(corpus["window_state_gen2_recreated"])
				proc.emitLine(corpus["first_frame_stale_gen1"])
				proc.emitLine(corpus["first_frame_zero_gen"])
				time.Sleep(40 * time.Millisecond)
				proc.emitLine(corpus["first_frame_gen2_verified"])
			}()
			return proc, nil
		},
	}

	adapter := New(Config{
		VMConfig:            testVMConfig(),
		VMDir:               t.TempDir(),
		Launcher:            launcher,
		BinaryCaps:          &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true},
		ACPIShutdownTimeout: 80 * time.Millisecond,
		NativeOpts:          NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12"},
		PromptSink:          events,
		ProbeHostWindow:     func(uint32) (uint64, bool, bool) { return 262660, true, true },
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) {
			return alive.Load(), nil
		},
	})
	defer adapter.Close()

	store := journal.NewStore(t.TempDir())
	var triggered atomic.Bool
	ovl := &recordingOverlay{
		onUpdate: func(st overlay.CardState) {
			switch st.Mode {
			case overlay.ModeHidden:
				if proc != nil && triggered.CompareAndSwap(false, true) {
					go proc.emitLine(corpus["input_hotkey_exit_prompt"])
				}
			case overlay.ModeExitPrompt:
				go func() {
					events <- supervisor.PromptEvent{Kind: "action", SessionGen: st.SessionGen, Action: overlay.ActionShutdown}
				}()
			case overlay.ModeForceConfirm:
				curGen := st.SessionGen
				go func() {
					events <- supervisor.PromptEvent{Kind: "action", Action: overlay.ActionForceStop, SessionGen: curGen + 999}
					time.Sleep(25 * time.Millisecond)
					events <- supervisor.PromptEvent{Kind: "action", Action: overlay.ActionForceStop, SessionGen: curGen}
				}()
			}
		},
	}

	sup := supervisor.New(supervisor.Config{
		VMName:  "e2e-stale",
		Store:   store,
		Runtime: adapter,
		Host:    &stubHost{},
		Overlay: ovl,
		Events:  events,
	})
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("stale-gen E2E failed: %v", err)
	}
	if proc.acpiCount.Load() != 1 || proc.forceCount.Load() != 1 {
		t.Fatalf("expected 1 ACPI + 1 confirmed ForceStop, got acpi=%d force=%d", proc.acpiCount.Load(), proc.forceCount.Load())
	}
}

func TestE2EUnconfirmedOSExitAndPreSpawnAndSingleWaitFaultInjection(t *testing.T) {
	corpus := loadTestCorpus(t)

	// 1. Unconfirmed OS exit blocks host restore & preserves WAL!
	events := make(chan supervisor.PromptEvent, 32)
	launcher := &scriptedLauncher{
		onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
			p := newScriptedVMMProc(t, 6161, []string{"display.first_frame", "display.window_state", "input.hotkey"}, "")
			go func() {
				p.emitLine(corpus["ready_v1"])
				time.Sleep(10 * time.Millisecond)
				p.emitLine(corpus["window_state_gen1_created"])
				p.emitLine(corpus["first_frame_gen1_verified"])
				time.Sleep(30 * time.Millisecond)
				p.finish(0, nil)
			}()
			return p, nil
		},
	}
	adapter := New(Config{
		VMConfig:             testVMConfig(),
		VMDir:                t.TempDir(),
		Launcher:             launcher,
		BinaryCaps:           &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true},
		NativeOpts:           NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12"},
		PromptSink:           events,
		ProbeHostWindow:      func(uint32) (uint64, bool, bool) { return 197124, true, true },
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) { return true, nil },
	})
	defer adapter.Close()

	store := journal.NewStore(t.TempDir())
	hostOps := &stubHost{}
	sup := supervisor.New(supervisor.Config{
		VMName:  "e2e-stuck-vmm",
		Store:   store,
		Runtime: adapter,
		Host:    hostOps,
		Events:  events,
	})
	if err := sup.Run(context.Background()); !errors.Is(err, supervisor.ErrVMMExitUnconfirmed) {
		t.Fatalf("expected ErrVMMExitUnconfirmed, got %v", err)
	}
	if hostOps.restoreCount.Load() != 0 {
		t.Fatalf("RestoreDesktopFirst ran %d times while VMM OS process was still alive!", hostOps.restoreCount.Load())
	}

	// 2. Pre-spawn failure (ErrUnsupportedLoadState) MUST NOT mark vmmLaunched or fail with sessionGen error (P1-2)!
	preSpawnStore := journal.NewStore(t.TempDir())
	preSpawnHost := &stubHost{}
	preSpawnAdapter := New(Config{
		VMConfig:   testVMConfig(),
		VMDir:      t.TempDir(),
		BinaryCaps: &BinaryCapabilities{},
		NativeOpts: NativeLaunchOptions{LoadStatePath: `C:\vms\state.bin`},
	})
	preSpawnSup := supervisor.New(supervisor.Config{
		VMName:  "e2e-prespawn-fail",
		Store:   preSpawnStore,
		Runtime: preSpawnAdapter,
		Host:    preSpawnHost,
	})
	err := preSpawnSup.Run(context.Background())
	if !errors.Is(err, ErrUnsupportedLoadState) {
		t.Fatalf("pre-spawn failure err = %v, want ErrUnsupportedLoadState", err)
	}
	if errors.Is(err, supervisor.ErrVMMExitUnconfirmed) {
		t.Fatalf("pre-spawn failure must NOT fail with ErrVMMExitUnconfirmed: %v", err)
	}
	if preSpawnHost.restoreCount.Load() != 1 {
		t.Fatalf("host restore should cleanly unwind after pre-spawn failure, got %d", preSpawnHost.restoreCount.Load())
	}

	// 3. Pre-ready timeout MUST call underlying Process.Wait() AT MOST ONCE (P1-1)!
	var timeoutProc *scriptedVMMProc
	timeoutLauncher := &scriptedLauncher{
		onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
			timeoutProc = newScriptedVMMProc(t, 6262, nil, "")
			return timeoutProc, nil // never emits ready
		},
	}
	timeoutAdapter := New(Config{
		VMConfig:             testVMConfig(),
		VMDir:                t.TempDir(),
		Launcher:             timeoutLauncher,
		BinaryCaps:           &BinaryCapabilities{},
		ReadyTimeout:         60 * time.Millisecond,
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) { return false, nil },
	})
	failed := errors.New("cannot save spawn")
	if _, err := timeoutAdapter.Launch(t.Context(), supervisor.LaunchRequest{OnSpawned: func(pid uint32, ct int64) error {
		if pid != 6262 || ct <= 0 {
			t.Fatal("bad identity")
		}
		return failed
	}}); !errors.Is(err, failed) || timeoutProc.waitCalls.Load() != 1 {
		t.Fatal("unready VMM not reaped on WAL failure", err)
	}
	info, lErr := timeoutAdapter.Launch(context.Background(), supervisor.LaunchRequest{})
	if lErr == nil || !info.ProcessSpawned || info.VMMPID != 6262 {
		t.Fatalf("pre-ready timeout = (%+v, %v), want ProcessSpawned=true pid=6262 error", info, lErr)
	}
	_ = timeoutAdapter.AbortUnready(context.Background())
	if _, wErr := timeoutAdapter.WaitExit(context.Background(), info.SessionGen); wErr != nil {
		t.Fatalf("WaitExit after AbortUnready: %v", wErr)
	}
	if calls := timeoutProc.waitCalls.Load(); calls != 1 {
		t.Fatalf("Process.Wait() called %d times, want strictly 1", calls)
	}

	// 4. Fullscreen without engine input.hotkey AND without host hotkey MUST fail closed (P1-6)!
	noHotkeyLauncher := &scriptedLauncher{
		onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
			p := newScriptedVMMProc(t, 6363, []string{"display.first_frame", "display.window_state"}, "")
			go p.emitLine(corpus["ready_v1"])
			return p, nil
		},
	}
	noHotkeyAdapter := New(Config{
		VMConfig:             testVMConfig(),
		VMDir:                t.TempDir(),
		Launcher:             noHotkeyLauncher,
		BinaryCaps:           &BinaryCapabilities{NativeFullscreen: true},
		NativeOpts:           NativeLaunchOptions{NativeFullscreen: true},
		HasHostHotkeyChannel: false,
	})
	if _, err := noHotkeyAdapter.Launch(context.Background(), supervisor.LaunchRequest{}); !errors.Is(err, ErrNoExitHotkeyChannel) {
		t.Fatalf("fullscreen without exit hotkey err = %v, want ErrNoExitHotkeyChannel", err)
	}
	_ = noHotkeyAdapter.AbortUnready(context.Background())
}

func TestFingerprintMismatchNeverRunsHelpOrLauncher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vmm.exe")
	if err := os.WriteFile(path, []byte("substituted"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, digest := range []string{strings.Repeat("a", 64), strings.Repeat("g", 64), " "} {
		for _, caps := range []*BinaryCapabilities{nil, {SHA256: digest}} {
			launcher := &scriptedLauncher{}
			a := New(Config{VMMPath: path, Launcher: launcher, BinaryCaps: caps, NativeOpts: NativeLaunchOptions{ExpectedBinarySHA256: digest}})
			probes := 0
			a.probe = func(context.Context, string) ([]byte, error) { probes++; return nil, nil }
			_, err := a.Launch(t.Context(), supervisor.LaunchRequest{})
			a.Close()
			if !errors.Is(err, ErrArtifactFingerprintMismatch) || probes != 0 || launcher.attempts != 0 {
				t.Fatalf("digest=%q supplied=%v err=%v probes=%d launches=%d", digest, caps, err, probes, launcher.attempts)
			}
		}
	}
}

func TestE2EColdRebootExitCode10AndReliableExitDeliveryWhenSinkFull(t *testing.T) {
	corpus := loadTestCorpus(t)
	// Intentionally tiny buffer (cap=1) actually pre-filled with a stale event so
	// emitPromptReliable MUST block and deliver vmm_exited once drained (P1-8)!
	events := make(chan supervisor.PromptEvent, 1)
	events <- supervisor.PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+Shift+F12"}
	var alive atomic.Bool

	launcher := &scriptedLauncher{
		onLaunch: func(attempt int, _ string, _ []string) (vmmproto.Process, error) {
			alive.Store(true)
			p := newScriptedVMMProc(t, 7000+attempt, []string{"vm.load_state", "display.first_frame", "display.window_state", "input.hotkey"}, "")
			go func() {
				p.emitLine(corpus["ready_v1"])
				time.Sleep(10 * time.Millisecond)
				p.emitLine(corpus["window_state_gen1_created"])
				p.emitLine(corpus["first_frame_gen1_verified"])
				time.Sleep(25 * time.Millisecond)
				alive.Store(false)
				if attempt == 1 {
					p.emitLine(corpus["state_stopped_reboot"])
					p.finish(vmmproto.ExitCodeReboot, nil)
				} else {
					p.emitLine(corpus["state_stopped_shutdown"])
					p.finish(0, nil)
				}
			}()
			return p, nil
		},
	}

	path := filepath.Join(t.TempDir(), "vmm.exe")
	if err := os.WriteFile(path, []byte("verified"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := reclaim.HashFileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	adapter := New(Config{
		VMConfig:             testVMConfig(),
		VMDir:                t.TempDir(),
		Launcher:             launcher,
		VMMPath:              path,
		BinaryCaps:           &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true, LoadState: true},
		NativeOpts:           NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12", ExpectedBinarySHA256: digest, LoadStatePath: "snapshot.bin"},
		PromptSink:           events,
		ProbeHostWindow:      func(uint32) (uint64, bool, bool) { return 197124, true, true },
		VerifyOSProcessAlive: func(uint32, int64) (bool, error) { return alive.Load(), nil },
	})
	defer adapter.Close()

	sup := supervisor.New(supervisor.Config{
		VMName:  "e2e-reboot",
		Store:   journal.NewStore(t.TempDir()),
		Runtime: adapter,
		Host:    &stubHost{},
		Events:  events,
	})
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("cold reboot E2E failed: %v", err)
	}
	if launcher.attempts != 2 {
		t.Fatalf("launcher attempts = %d, want 2 (initial + reboot)", launcher.attempts)
	}
	if sup.State() != journal.StateCompleted {
		t.Fatalf("final state = %q, want completed", sup.State())
	}

	if !slices.Contains(launcher.allArgs[0], "--load-state") || slices.Contains(launcher.allArgs[1], "--load-state") || slices.Contains(launcher.allArgs[1], "snapshot.bin") {
		t.Fatalf("expected one resume then cold reboot: %v", launcher.allArgs)
	}

	// Verify control_disconnected is also reliably delivered when PromptSink is full (P1-8).
	fullSink := make(chan supervisor.PromptEvent, 1)
	fullSink <- supervisor.PromptEvent{Kind: "hotkey", SessionGen: 999} // pre-fill!
	var discProc *scriptedVMMProc
	discAdapter := New(Config{
		VMConfig: testVMConfig(),
		VMDir:    t.TempDir(),
		Launcher: &scriptedLauncher{
			onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
				discProc = newScriptedVMMProc(t, 7200, []string{"display.first_frame", "display.window_state", "input.hotkey"}, "")
				go discProc.emitLine(corpus["ready_v1"])
				return discProc, nil
			},
		},
		BinaryCaps: &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true},
		NativeOpts: NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12"},
		PromptSink: fullSink,
	})
	defer discAdapter.Close()
	if _, err := discAdapter.Launch(context.Background(), supervisor.LaunchRequest{}); err != nil {
		t.Fatalf("Launch(disc): %v", err)
	}
	// Close stdout while process stays alive (Wait still blocked) -> control_disconnected!
	_ = discProc.stdoutW.Close()
	time.Sleep(30 * time.Millisecond)
	// Drain pre-filled item, then read reliable control_disconnected event!
	<-fullSink
	select {
	case ev := <-fullSink:
		if ev.Kind != "control_disconnected" {
			t.Fatalf("expected control_disconnected after draining full sink, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("control_disconnected was dropped when PromptSink was full")
	}
	discProc.finish(0, nil)

	// Deterministic vmm_exited full-sink test (no concurrent Supervisor consumer):
	// pre-fill cap=1 sink -> exit process -> verify vmm_exited blocks without
	// dropping -> drain placeholder -> assert vmm_exited arrives with exact ExitCode!
	exitSink := make(chan supervisor.PromptEvent, 1)
	exitSink <- supervisor.PromptEvent{Kind: "hotkey", SessionGen: 777}
	var exitProc *scriptedVMMProc
	exitAdapter := New(Config{
		VMConfig: testVMConfig(),
		VMDir:    t.TempDir(),
		Launcher: &scriptedLauncher{
			onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
				exitProc = newScriptedVMMProc(t, 7250, []string{"display.first_frame", "display.window_state", "input.hotkey"}, "")
				go exitProc.emitLine(corpus["ready_v1"])
				return exitProc, nil
			},
		},
		BinaryCaps: &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true},
		NativeOpts: NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12"},
		PromptSink: exitSink,
	})
	defer exitAdapter.Close()
	if _, err := exitAdapter.Launch(context.Background(), supervisor.LaunchRequest{}); err != nil {
		t.Fatalf("Launch(exit full sink): %v", err)
	}
	exitProc.finish(vmmproto.ExitCodeReboot, nil)
	time.Sleep(40 * time.Millisecond)
	<-exitSink
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-exitSink:
			if ev.Kind == "control_disconnected" {
				continue
			}
			if ev.Kind != "vmm_exited" || ev.ExitCode != vmmproto.ExitCodeReboot {
				t.Fatalf("expected reliable vmm_exited(code=10) after draining full sink, got %+v", ev)
			}
			return
		case <-deadline:
			t.Fatal("vmm_exited was dropped when PromptSink was full")
		}
	}
}

func TestD3LegacyBinaryDowngradeAndArtifactFingerprintAndCorpusValidation(t *testing.T) {
	// 1. Exact token matching rejects substring false-positives (P1-5).
	caps := ParseBootHelpCapabilities("note: --native-fullscreen-legacy is deprecated")
	if caps.NativeFullscreen {
		t.Fatal("ParseBootHelpCapabilities must match exact tokens, not substrings")
	}

	// 2. Legacy binary rejects --load-state fail-closed!
	if _, err := BuildNativeBootArgs(testVMConfig(), "serial.log", NativeLaunchOptions{
		LoadStatePath: `C:\vms\state.bin`,
	}, BinaryCapabilities{}); !errors.Is(err, ErrUnsupportedLoadState) {
		t.Fatalf("legacy + load-state = %v, want ErrUnsupportedLoadState", err)
	}

	// 3. --load-state with missing OR 64 non-hex SHA-256 MUST fail closed (P1-5)!
	if _, err := BuildNativeBootArgs(testVMConfig(), "serial.log", NativeLaunchOptions{
		LoadStatePath: `C:\vms\state.bin`,
	}, BinaryCapabilities{LoadState: true}); !errors.Is(err, ErrArtifactFingerprintMismatch) {
		t.Fatalf("load-state without SHA-256 = %v, want ErrArtifactFingerprintMismatch", err)
	}
	nonHex64 := strings.Repeat("z", 64)
	if _, err := BuildNativeBootArgs(testVMConfig(), "serial.log", NativeLaunchOptions{
		LoadStatePath:        `C:\vms\state.bin`,
		ExpectedBinarySHA256: nonHex64,
	}, BinaryCapabilities{LoadState: true, SHA256: nonHex64}); !errors.Is(err, ErrArtifactFingerprintMismatch) {
		t.Fatalf("load-state with 64 non-hex chars = %v, want ErrArtifactFingerprintMismatch", err)
	}

	// 3b. WaitClientFirstFrame MUST reject mismatched host HWND when info.HWND != 0 (P2-2)!
	corpus := loadTestCorpus(t)
	var mismatchProc *scriptedVMMProc
	mismatchAdapter := New(Config{
		VMConfig: testVMConfig(),
		VMDir:    t.TempDir(),
		Launcher: &scriptedLauncher{
			onLaunch: func(_ int, _ string, _ []string) (vmmproto.Process, error) {
				mismatchProc = newScriptedVMMProc(t, 7300, []string{"display.first_frame", "display.window_state", "input.hotkey"}, "")
				go func() {
					mismatchProc.emitLine(corpus["ready_v1"])
					time.Sleep(10 * time.Millisecond)
					mismatchProc.emitLine(corpus["window_state_gen1_created"])
					mismatchProc.emitLine(corpus["first_frame_gen1_verified"])
				}()
				return mismatchProc, nil
			},
		},
		BinaryCaps:        &BinaryCapabilities{NativeFullscreen: true, ExitHotkey: true},
		NativeOpts:        NativeLaunchOptions{NativeFullscreen: true, ExitHotkey: "Ctrl+Shift+F12"},
		FirstFrameTimeout: 120 * time.Millisecond,
		// Engine reports HWND=197124, host reports a DIFFERENT window HWND=999999!
		ProbeHostWindow: func(uint32) (uint64, bool, bool) { return 999999, true, true },
	})
	defer mismatchAdapter.Close()
	mInfo, mErr := mismatchAdapter.Launch(context.Background(), supervisor.LaunchRequest{})
	if mErr != nil {
		t.Fatalf("Launch(hwnd mismatch): %v", mErr)
	}
	if _, ffErr := mismatchAdapter.WaitFirstFrame(context.Background(), mInfo.SessionGen); ffErr == nil {
		t.Fatal("WaitFirstFrame MUST NOT succeed when host HWND != engine info.HWND")
	}
	mismatchProc.finish(0, nil)

	// 4. Corpus validator rejects empty JSON-RPC responses & missing event fields (P2-1).
	for _, bad := range []string{
		`{"id":1}`,
		`{"id":1,"result":null}`,
		`{"event":"display.window_state","window_created":true}`,
		`{"event":"input.hotkey","hotkey":"Ctrl+Shift+F12"}`,
	} {
		if err := ValidateWireLine([]byte(bad)); err == nil {
			t.Fatalf("ValidateWireLine(%s) = nil, want error", bad)
		}
	}

	// 5. Optional host fyrun.exe capability & SHA-256 probe (runs when REIMS_TEST_FYRUN_EXE is set).
	realFyRun := os.Getenv("REIMS_TEST_FYRUN_EXE")
	if _, err := os.Stat(realFyRun); realFyRun != "" && err == nil {
		probed, err := ProbeBinaryCapabilities(context.Background(), realFyRun)
		if err != nil {
			t.Fatalf("ProbeBinaryCapabilities(%s): %v", realFyRun, err)
		}
		if len(probed.SHA256) != 64 || !probed.NativeFullscreen || !probed.ExitHotkey || !probed.LoadState || !probed.SaveStateOnExit || !probed.PrefaultLimitMiB {
			t.Fatalf("expected 64-hex SHA-256 + all 5 v1.5 capabilities on local fyrun.exe, got %+v", probed)
		}
	}
}
