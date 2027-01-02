package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestCachedQMPResolverCachesExistingSocketAndInvalidatesOnMissingOrEvent(t *testing.T) {
	dir := t.TempDir()
	sockA := filepath.Join(dir, "a.qmp")
	sockB := filepath.Join(dir, "b.qmp")
	if err := os.WriteFile(sockA, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sockB, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	probes := 0
	current := sockA
	r := newCachedQMPResolver(
		func(string) string { return filepath.Join(dir, "fallback.qmp") },
		func(context.Context, string) (string, bool) {
			probes++
			return current, true
		},
	)

	ctx := t.Context()
	if got := r.Resolve(ctx, dir); got != sockA || probes != 1 {
		t.Fatalf("first resolve = (%q, probes=%d), want (%q, 1)", got, probes, sockA)
	}
	// Second call hits cache without running probe again.
	if got := r.Resolve(ctx, dir); got != sockA || probes != 1 {
		t.Fatalf("cached resolve = (%q, probes=%d), want (%q, 1)", got, probes, sockA)
	}

	// Removing the cached socket invalidates the cache and triggers a fresh probe.
	if err := os.Remove(sockA); err != nil {
		t.Fatal(err)
	}
	current = sockB
	if got := r.Resolve(ctx, dir); got != sockB || probes != 2 {
		t.Fatalf("re-probe after removal = (%q, probes=%d), want (%q, 2)", got, probes, sockB)
	}

	// Explicit lifecycle invalidation forces re-probe even when socket still exists.
	r.Invalidate(dir)
	if got := r.Resolve(ctx, dir); got != sockB || probes != 3 {
		t.Fatalf("re-probe after Invalidate = (%q, probes=%d), want (%q, 3)", got, probes, sockB)
	}
}

func TestCachedQMPResolverBacksOffAfterFailedProbe(t *testing.T) {
	dir := t.TempDir()
	fallbackPath := filepath.Join(dir, "fallback.qmp")
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	probes := 0
	r := newCachedQMPResolver(
		func(string) string { return fallbackPath },
		func(context.Context, string) (string, bool) {
			probes++
			return fallbackPath, false
		},
	)
	r.now = func() time.Time { return now }

	ctx := t.Context()
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 1 {
		t.Fatalf("initial failed probe = (%q, probes=%d), want (%q, 1)", got, probes, fallbackPath)
	}
	// Within backoff window, skip probe and return fallback immediately.
	now = now.Add(5 * time.Second)
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 1 {
		t.Fatalf("backoff resolve = (%q, probes=%d), want (%q, 1)", got, probes, fallbackPath)
	}
	// Past backoff window, re-probe once.
	now = now.Add(qmpProbeBackoff)
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 2 {
		t.Fatalf("post-backoff resolve = (%q, probes=%d), want (%q, 2)", got, probes, fallbackPath)
	}
}

func TestResolverPrefersFyRunStateWithoutQMPProbe(t *testing.T) {
	dir := t.TempDir()
	writeState := func(endpoint string) {
		t.Helper()
		raw, err := json.Marshal(fyRunStateRecord{PID: 4242, CreatedAt: 123456, Endpoint: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fyRunStateFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	probes := 0
	r := newCachedQMPResolver(
		func(string) string { return filepath.Join(dir, "qmp.sock") },
		func(context.Context, string) (string, bool) {
			probes++
			return filepath.Join(dir, "qmp.sock"), true
		},
	)

	// Windows named-pipe endpoint from fyrun.state.json bypasses QMP probe.
	pipeEndpoint := `\\.\pipe\reims-fyrun-0123456789abcdef`
	writeState(pipeEndpoint)
	if got := r.Resolve(t.Context(), dir); got != pipeEndpoint || probes != 0 {
		t.Fatalf("pipe resolve = (%q, probes=%d), want (%q, 0)", got, probes, pipeEndpoint)
	}

	// Unix socket path from fyrun.state.json is normalized to fyrun:// scheme.
	unixSock := filepath.Join(dir, "fyrun.sock")
	writeState(unixSock)
	if got := r.Resolve(t.Context(), dir); got != "fyrun://"+unixSock || probes != 0 {
		t.Fatalf("unix resolve = (%q, probes=%d), want (%q, 0)", got, probes, "fyrun://"+unixSock)
	}

	// Injected custom resolver overrides state file and QMP probe.
	r.customResolve = func(context.Context, string) (string, bool) {
		return "fyrun://custom-endpoint", true
	}
	if got := r.Resolve(t.Context(), dir); got != "fyrun://custom-endpoint" || probes != 0 {
		t.Fatalf("custom resolve = (%q, probes=%d), want (fyrun://custom-endpoint, 0)", got, probes)
	}
}

type fakeFyRunConsoleService struct {
	mu           sync.Mutex
	resolve      func(context.Context, string) string
	screendumps  []string
	keyEvents    []string
	mouseMoves   [][4]int
	forgottenDir []string
	closed       bool
}

func (f *fakeFyRunConsoleService) WithVM(ctx context.Context, _ string, op func(context.Context) error) error {
	return op(ctx)
}

func (f *fakeFyRunConsoleService) Screendump(ctx context.Context, vmDir, path string) (string, error) {
	ep := f.resolve(ctx, vmDir)
	f.mu.Lock()
	f.screendumps = append(f.screendumps, ep+"->"+path)
	f.mu.Unlock()
	return "png", nil
}

func (f *fakeFyRunConsoleService) ScreendumpDisplay(ctx context.Context, vmDir, path, _ string, _ int) (string, error) {
	return f.Screendump(ctx, vmDir, path)
}

func (f *fakeFyRunConsoleService) TypeText(ctx context.Context, vmDir, text string, _ func(done, total int)) (int, error) {
	ep := f.resolve(ctx, vmDir)
	f.mu.Lock()
	f.keyEvents = append(f.keyEvents, ep+":type:"+text)
	f.mu.Unlock()
	return len(text), nil
}

func (f *fakeFyRunConsoleService) Forget(_ context.Context, vmDir string) error {
	f.mu.Lock()
	f.forgottenDir = append(f.forgottenDir, vmDir)
	f.mu.Unlock()
	return nil
}

func (f *fakeFyRunConsoleService) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func (f *fakeFyRunConsoleService) SendPasteShortcut(context.Context, string) error { return nil }
func (f *fakeFyRunConsoleService) SendPasteShortcutCombo(context.Context, string, string) error {
	return nil
}
func (f *fakeFyRunConsoleService) SendAbsoluteClickAndPaste(context.Context, string, float64, float64, bool, string, time.Duration) error {
	return nil
}
func (f *fakeFyRunConsoleService) PointerAvailable(context.Context, string) (bool, error) {
	return true, nil
}
func (f *fakeFyRunConsoleService) MouseMove(ctx context.Context, vmDir string, x, y, w, h int) error {
	_ = f.resolve(ctx, vmDir)
	f.mu.Lock()
	f.mouseMoves = append(f.mouseMoves, [4]int{x, y, w, h})
	f.mu.Unlock()
	return nil
}
func (f *fakeFyRunConsoleService) MouseButton(context.Context, string, string, bool) error {
	return nil
}
func (f *fakeFyRunConsoleService) MouseButtonAt(context.Context, string, int, int, int, int, string, bool) error {
	return nil
}
func (f *fakeFyRunConsoleService) MouseClick(context.Context, string, string) error { return nil }
func (f *fakeFyRunConsoleService) MouseScroll(context.Context, string, int, bool) error {
	return nil
}
func (f *fakeFyRunConsoleService) PressKey(ctx context.Context, vmDir, key string, _ ...string) error {
	ep := f.resolve(ctx, vmDir)
	f.mu.Lock()
	f.keyEvents = append(f.keyEvents, ep+":press:"+key)
	f.mu.Unlock()
	return nil
}
func (f *fakeFyRunConsoleService) SendKey(context.Context, string, string, bool) error { return nil }
func (f *fakeFyRunConsoleService) ReleaseInputs(context.Context, string, []string, []string) error {
	return nil
}

func TestComputerUseFyRunOperationsAndSupervisorRebootNotification(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	t.Cleanup(reg.DisposeAll)

	vmDir := t.TempDir()
	pipe1 := `\\.\pipe\reims-fyrun-1111111111111111`
	pipe2 := `\\.\pipe\reims-fyrun-2222222222222222`
	writeState := func(pid int, ep string) {
		t.Helper()
		raw, err := json.Marshal(fyRunStateRecord{PID: pid, CreatedAt: 100, Endpoint: ep})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, fyRunStateFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeState(1001, pipe1)

	var fake *fakeFyRunConsoleService
	rebootCh := make(chan VMRebootNotification, 2)
	cb := HostCallbacks{
		NewComputerUseService: func(resolve func(context.Context, string) string) ComputerUseService {
			fake = &fakeFyRunConsoleService{resolve: resolve}
			return fake
		},
		OnVMReboot: func(ev VMRebootNotification) {
			rebootCh <- ev
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())

	rawSvc, ok := reg.LookupService(ServiceComputerUse)
	if !ok {
		t.Fatal("expected ServiceComputerUse registered")
	}
	svc, ok := rawSvc.(ComputerUseService)
	if !ok || svc != fake {
		t.Fatalf("expected injected ComputerUseService, got %T", rawSvc)
	}

	// Route screenshot, pointer move, and keyboard dispatch via unified ComputerUseService.
	format, err := svc.Screendump(t.Context(), vmDir, "frame1.png")
	if err != nil || format != "png" {
		t.Fatalf("Screendump = (%q, %v)", format, err)
	}
	if err := svc.MouseMove(t.Context(), vmDir, 100, 200, 1280, 720); err != nil {
		t.Fatalf("MouseMove: %v", err)
	}
	if _, err := svc.TypeText(t.Context(), vmDir, "hi", nil); err != nil {
		t.Fatalf("TypeText: %v", err)
	}
	if err := svc.PressKey(t.Context(), vmDir, "ret"); err != nil {
		t.Fatalf("PressKey: %v", err)
	}

	fake.mu.Lock()
	if len(fake.screendumps) != 1 || fake.screendumps[0] != pipe1+"->frame1.png" {
		t.Fatalf("unexpected screendumps: %v", fake.screendumps)
	}
	if len(fake.mouseMoves) != 1 || fake.mouseMoves[0] != [4]int{100, 200, 1280, 720} {
		t.Fatalf("unexpected mouseMoves: %v", fake.mouseMoves)
	}
	if len(fake.keyEvents) != 2 || fake.keyEvents[0] != pipe1+":type:hi" || fake.keyEvents[1] != pipe1+":press:ret" {
		t.Fatalf("unexpected keyEvents: %v", fake.keyEvents)
	}
	fake.mu.Unlock()

	// Simulate FyRun supervisor reboot (exit code 10 -> new PID & control pipe).
	writeState(2002, pipe2)
	reg.Hooks().DispatchObserve(plugin.EventVMAfterStart, plugin.VMEventPayload{
		VMName:   "tahoe",
		VMDir:    vmDir,
		DriverID: IDDriverReimsMacOS,
		PID:      2002,
		Extra: map[string]any{
			"runtime_kind": rt.FyRunKind,
			"reboot":       true,
			"attempt":      2,
			"endpoint":     pipe2,
		},
	})

	select {
	case ev := <-rebootCh:
		if ev.VMName != "tahoe" || ev.Mode != VMRebootModeSupervisor || ev.Attempt != 2 || ev.PID != 2002 || ev.Endpoint != pipe2 {
			t.Fatalf("unexpected reboot notification: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for FyRun supervisor reboot notification")
	}

	fake.mu.Lock()
	forgotCount := len(fake.forgottenDir)
	fake.mu.Unlock()
	if forgotCount == 0 {
		t.Fatal("expected supervisor reboot to forget stale console session")
	}

	// Next screenshot resolves the updated FyRun control pipe cleanly.
	if _, err := svc.Screendump(t.Context(), vmDir, "frame2.png"); err != nil {
		t.Fatalf("post-reboot Screendump: %v", err)
	}
	fake.mu.Lock()
	if len(fake.screendumps) != 2 || fake.screendumps[1] != pipe2+"->frame2.png" {
		t.Fatalf("expected post-reboot screendump on %s, got %v", pipe2, fake.screendumps)
	}
	fake.mu.Unlock()
}

func TestComputerUseRebootWatchSkipsQMPForFyRun(t *testing.T) {
	var watched []string
	var rebootEvents []VMRebootNotification
	fakeSvc := &fakeFyRunConsoleService{resolve: func(context.Context, string) string { return "" }}

	cu := &ComputerUseRuntime{
		Service: fakeSvc,
		Callbacks: HostCallbacks{
			StartColdReboot: func(vmName, qmpAddr string) {
				watched = append(watched, vmName+"@"+qmpAddr)
			},
			OnVMReboot: func(ev VMRebootNotification) {
				rebootEvents = append(rebootEvents, ev)
			},
		},
	}

	// FyRun runtime never installs a QMP cold-reboot watcher even if a stale action exists.
	mode := cu.ConfigureRebootWatch(VMRebootWatchRequest{
		VMName:      "fyrun-mac",
		VMDir:       t.TempDir(),
		RuntimeKind: rt.FyRunKind,
		PostStart: []plugin.PostStartAction{
			{Kind: "qmp.watch_cold_reboot", Params: map[string]any{"qmp_addr": "/tmp/stale.qmp"}},
		},
	})
	if mode != VMRebootModeSupervisor || len(watched) != 0 {
		t.Fatalf("FyRun ConfigureRebootWatch = (%q, watched=%v), want (%q, [])", mode, watched, VMRebootModeSupervisor)
	}

	// FyRun detected via fyrun.state.json also bypasses qmp.watch_cold_reboot.
	fyDir := t.TempDir()
	raw, _ := json.Marshal(fyRunStateRecord{PID: 55, Endpoint: `\\.\pipe\reims-fyrun-aaaaaaaaaaaaaaaa`})
	if err := os.WriteFile(filepath.Join(fyDir, fyRunStateFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if mode := cu.ConfigureRebootWatch(VMRebootWatchRequest{
		VMName: "fyrun-auto",
		VMDir:  fyDir,
		PostStart: []plugin.PostStartAction{
			{Kind: "qmp.watch_cold_reboot", Params: map[string]any{"qmp_addr": "/tmp/stale.qmp"}},
		},
	}); mode != VMRebootModeSupervisor || len(watched) != 0 {
		t.Fatalf("state-detected FyRun ConfigureRebootWatch = (%q, watched=%v)", mode, watched)
	}

	// ResolveEndpoint reads the FyRun control pipe directly.
	if ep := cu.ResolveEndpoint(t.Context(), fyDir); ep != `\\.\pipe\reims-fyrun-aaaaaaaaaaaaaaaa` {
		t.Fatalf("ResolveEndpoint(fyDir) = %q", ep)
	}

	// Direct supervisor reboot handling resets console session and emits notification.
	if err := cu.HandleSupervisorReboot(t.Context(), VMRebootNotification{
		VMName:  "fyrun-auto",
		VMDir:   fyDir,
		Attempt: 3,
		PID:     77,
	}); err != nil {
		t.Fatalf("HandleSupervisorReboot: %v", err)
	}
	if len(rebootEvents) != 1 || rebootEvents[0].Endpoint != `\\.\pipe\reims-fyrun-aaaaaaaaaaaaaaaa` {
		t.Fatalf("rebootEvents = %+v", rebootEvents)
	}
	if len(fakeSvc.forgottenDir) != 1 || fakeSvc.forgottenDir[0] != fyDir {
		t.Fatalf("forgottenDir = %v, want [%s]", fakeSvc.forgottenDir, fyDir)
	}

	// Legacy QEMU VM with qmp.watch_cold_reboot still activates StartColdReboot.
	qemuMode := cu.ConfigureRebootWatch(VMRebootWatchRequest{
		VMName:      "qemu-mac",
		VMDir:       t.TempDir(),
		RuntimeKind: rt.DefaultKind,
		PostStart: []plugin.PostStartAction{
			{Kind: "qmp.watch_cold_reboot", Params: map[string]any{"qmp_addr": "/tmp/qemu.qmp"}},
		},
	})
	if qemuMode != VMRebootModeQMP || len(watched) != 1 || watched[0] != "qemu-mac@/tmp/qemu.qmp" {
		t.Fatalf("QEMU ConfigureRebootWatch = (%q, watched=%v)", qemuMode, watched)
	}
}
