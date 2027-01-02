package displayctl

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

type stubDriver struct {
	id         string
	caps       []string
	state      driver.NativeDisplayState
	fsCalls    []bool
	focusCalls int
	showCalls  int
}

func (s *stubDriver) DisplayDrivers(id string) (driver.NativeDisplayDriver, driver.WindowDriver, error) {
	if s.id != id {
		return nil, nil, errors.New("unknown driver")
	}
	var nd driver.NativeDisplayDriver
	var wd driver.WindowDriver
	if driver.HasCapability(s.caps, driver.CapNativeDisplay) {
		nd = s
	}
	if driver.HasCapability(s.caps, driver.CapWindow) {
		wd = s
	}
	return nd, wd, nil
}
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
	const drvID = "reims.driver.linux-fyrun"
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
	router := d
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

type testVM driver.VMListItem

func (v testVM) DisplayIdentity() (string, string, string, []string) {
	return v.DriverID, v.Name, v.State, v.Capabilities
}

func TestFocusHostedDisplayRoutesCapWindowAndCapNativeDisplay(t *testing.T) {
	d := &stubDriver{id: "test.window", caps: []string{driver.CapHosted, driver.CapWindow}}
	router := d

	handled, err := FocusHostedDisplay(context.Background(), router, testVM{
		Name:         "win",
		DriverID:     d.id,
		State:        "stopped",
		Capabilities: d.caps,
	})
	if !handled || !errors.Is(err, driver.ErrVMNotRunning) {
		t.Fatalf("FocusHostedDisplay(stopped) = (%v, %v), want (true, ErrVMNotRunning)", handled, err)
	}
	handled, err = FocusHostedDisplay(context.Background(), router, testVM{
		Name:         "win",
		DriverID:     d.id,
		State:        "running",
		Capabilities: d.caps,
	})
	if !handled || err != nil || d.showCalls != 1 {
		t.Fatalf("FocusHostedDisplay(running) = (%v, %v, calls=%d), want (true, nil, 1)", handled, err, d.showCalls)
	}
}
