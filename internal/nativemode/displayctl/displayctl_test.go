package displayctl

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type stubDriver struct {
	id         string
	caps       []string
	state      driver.NativeDisplayState
	fsCalls    []bool
	focusCalls int
	showCalls  int
}

func (s *stubDriver) ID() string                                          { return s.id }
func (s *stubDriver) DisplayName() plugin.LocalizedText                   { return plugin.LocalizedText{EnUS: s.id} }
func (s *stubDriver) RuntimeKind() string                                 { return "reims-vmm" }
func (s *stubDriver) RuntimeAPIRange() string                             { return "^1.0.0" }
func (s *stubDriver) Capabilities() []string                              { return s.caps }
func (s *stubDriver) CreateSchema() *plugin.SettingsSchema                { return nil }
func (s *stubDriver) SettingsSchema() *plugin.SettingsSchema              { return nil }
func (s *stubDriver) List(context.Context) ([]driver.VMInfo, error)       { return nil, nil }
func (s *stubDriver) Show(context.Context, string) (driver.VMInfo, error) { return driver.VMInfo{}, nil }
func (s *stubDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}
func (s *stubDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}
func (s *stubDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (s *stubDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error { return nil }
func (s *stubDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	return driver.StartResult{}, nil
}
func (s *stubDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error   { return nil }
func (s *stubDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error { return nil }
func (s *stubDriver) DisplayState(context.Context, string) (driver.NativeDisplayState, error) {
	return s.state, nil
}
func (s *stubDriver) SetFullscreen(_ context.Context, _ string, fs bool) (bool, error) {
	s.fsCalls = append(s.fsCalls, fs)
	s.state.Fullscreen = fs
	return fs, nil
}
func (s *stubDriver) FocusDisplay(context.Context, string) error {
	s.focusCalls++
	return nil
}
func (s *stubDriver) ShowWindow(context.Context, string) error {
	s.showCalls++
	return nil
}

func newTestRouter(t *testing.T, d driver.Driver) *driver.Router {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: d.ID(), Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, d.ID(), d)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	return driver.NewRouter(reg, nil)
}

func TestEffectiveHotkeyFallback(t *testing.T) {
	if got := EffectiveHotkey("Alt+Tab"); got != host.DefaultFullscreenHotkey {
		t.Fatalf("EffectiveHotkey(invalid) = %q, want %q", got, host.DefaultFullscreenHotkey)
	}
	if got := EffectiveHotkey("control+shift+f"); got != "Ctrl+Shift+F" {
		t.Fatalf("EffectiveHotkey(valid) = %q, want Ctrl+Shift+F", got)
	}
}

func TestMatchHotkeyTriggerIdentityAndPIDReuseGuards(t *testing.T) {
	pid := uint32(os.Getpid())
	ct, ok := host.ProcessCreateTime(pid)
	if !ok {
		t.Skip("ProcessCreateTime unavailable on this platform")
	}
	const drvID = "reims.driver.linux-vmm"
	d := &stubDriver{
		id:   drvID,
		caps: []string{driver.CapHosted, driver.CapNativeDisplay},
		state: driver.NativeDisplayState{
			SessionGen:        5,
			DisplayPID:        pid,
			ProcessCreateTime: ct,
			Active:            true,
			WindowCreated:     true,
		},
	}
	router := newTestRouter(t, d)
	vms := []driver.VMListItem{{
		Name:         "gui",
		DriverID:     drvID,
		Dir:          "/vm/gui",
		State:        "running",
		Capabilities: d.caps,
	}}
	alwaysFG := func(uintptr, uint32) bool { return true }

	validTarget := host.IMETarget{
		VMName:     "gui",
		VMDir:      "/vm/gui",
		PID:        pid,
		DriverID:   drvID,
		SessionGen: 5,
		CreateTime: ct,
	}
	// Baseline valid identity MUST match so the negative assertions below prove
	// the exact field under test caused rejection.
	if vm, matched := matchHotkeyTriggerWithForeground(context.Background(), router, vms, validTarget, 1, alwaysFG); !matched || vm.Name != "gui" {
		t.Fatalf("expected valid hosted identity to match, got (%+v, %v)", vm, matched)
	}

	// PID reuse (mismatched CreateTime) MUST reject.
	reused := validTarget
	reused.CreateTime = ct + 1
	if _, matched := matchHotkeyTriggerWithForeground(context.Background(), router, vms, reused, 1, alwaysFG); matched {
		t.Fatal("expected mismatched ProcessCreateTime to be rejected")
	}

	// SessionGen drift MUST reject.
	staleGen := validTarget
	staleGen.SessionGen = 4
	if _, matched := matchHotkeyTriggerWithForeground(context.Background(), router, vms, staleGen, 1, alwaysFG); matched {
		t.Fatal("expected stale SessionGen to be rejected")
	}

	// Missing ProcessCreateTime on driver DisplayState MUST reject in ResolveHostedTarget.
	d.state.ProcessCreateTime = 0
	if _, ok := ResolveHostedTarget(context.Background(), router, vms[0]); ok {
		t.Fatal("expected ResolveHostedTarget to reject missing ProcessCreateTime")
	}
}

func TestFocusHostedDisplayRoutesCapWindowAndCapNativeDisplay(t *testing.T) {
	d := &stubDriver{id: "test.window", caps: []string{driver.CapHosted, driver.CapWindow}}
	router := newTestRouter(t, d)

	handled, err := FocusHostedDisplay(context.Background(), router, driver.VMInfo{
		Name:         "win",
		DriverID:     d.id,
		State:        "stopped",
		Capabilities: d.caps,
	})
	if !handled || !errors.Is(err, driver.ErrVMNotRunning) {
		t.Fatalf("FocusHostedDisplay(stopped) = (%v, %v), want (true, ErrVMNotRunning)", handled, err)
	}
	handled, err = FocusHostedDisplay(context.Background(), router, driver.VMInfo{
		Name:         "win",
		DriverID:     d.id,
		State:        "running",
		Capabilities: d.caps,
	})
	if !handled || err != nil || d.showCalls != 1 {
		t.Fatalf("FocusHostedDisplay(running) = (%v, %v, calls=%d), want (true, nil, 1)", handled, err, d.showCalls)
	}
}
