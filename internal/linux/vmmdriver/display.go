package vmmdriver

import (
	"context"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
)

var (
	_ driver.NativeDisplayDriver    = (*Driver)(nil)
	_ driver.GracefulShutdownDriver = (*Driver)(nil)
)

func (d *Driver) instanceCapabilities(cfg VMConfig) []string {
	caps := []string{
		driver.CapHosted,
		driver.CapGracefulShutdown,
		driver.CapConsole,
		driver.CapSSH,
		driver.CapCloudInit,
		driver.CapUEFIISO,
		driver.CapCreatePlan,
		driver.CapSnapshot,
		driver.CapCowClone,
	}
	if cfg.Display != nil && cfg.Display.Enabled && cfg.Display.Window {
		caps = append(caps, driver.CapNativeDisplay)
	}
	return caps
}

func verifyOwnedDisplayProcess(pid uint32, expectedCreateTime int64) error {
	if pid == 0 {
		return host.ErrDisplayWindowNotFound
	}
	if expectedCreateTime == 0 {
		return fmt.Errorf("reims-vmm display PID %d lacks verified process creation time", pid)
	}
	curCT, ok := host.ProcessCreateTime(pid)
	if !ok || curCT != expectedCreateTime {
		return fmt.Errorf("reims-vmm display PID %d ownership verification failed", pid)
	}
	return nil
}

func displayStateForSession(ctx context.Context, sess *Session) (driver.NativeDisplayState, bool, bool, error) {
	pid := uint32(sess.client.PID())
	state := driver.NativeDisplayState{
		SessionGen:        sess.SessionGen,
		DisplayPID:        pid,
		ProcessCreateTime: sess.ProcessCreateTime,
	}
	info, infoErr := sess.client.DisplayInfo(ctx)
	if infoErr == nil {
		state.WindowGen = info.WindowGen
		state.Width = info.Width
		state.Height = info.Height
		state.Active = info.Active
		state.FrameCount = info.FrameCount
		state.WindowCreated = info.WindowCreated
		state.Fullscreen = info.Fullscreen
		state.HWND = info.HWND
		if ff, winGen, ok := sess.client.FirstFrameSnapshot(); ok && winGen > 0 && state.WindowGen > 0 && ff.WindowGen == state.WindowGen {
			state.FullscreenPresented = ff.FullscreenPresented
			if ff.WindowCreated {
				state.WindowCreated = true
			}
			if ff.FrameCount > state.FrameCount {
				state.FrameCount = ff.FrameCount
			}
			if ff.Width > 0 && state.Width == 0 {
				state.Width = ff.Width
				state.Height = ff.Height
			}
		}
	}
	// Verify visibility and borderless fullscreen on the EXACT SAME non-minimized HWND.
	hostHWND := vmmproto.HostVisibleDisplayHWND(pid)
	hostVisible := hostHWND != 0
	if hostVisible {
		state.WindowCreated = true
		if state.HWND == 0 {
			state.HWND = uint64(hostHWND)
		}
	}
	hostFullscreen := hostVisible && host.IsWindowBorderlessFullscreen(hostHWND)
	if hostFullscreen {
		state.Fullscreen = true
	}
	return state, hostVisible, hostFullscreen, infoErr
}

// DisplayState reports the running VM's native display window state, verified
// process identity, and first-frame latch status.
func (d *Driver) DisplayState(ctx context.Context, name string) (driver.NativeDisplayState, error) {
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return driver.NativeDisplayState{}, err
	}
	if cfg.Display == nil || !cfg.Display.Enabled || !cfg.Display.Window {
		return driver.NativeDisplayState{}, fmt.Errorf("reims-vmm VM %q does not have a native display window enabled", cfg.Name)
	}
	sess := d.getSession(cfg.Name)
	if sess == nil || !sess.Running() {
		return driver.NativeDisplayState{}, fmt.Errorf("reims-vmm VM %q is not running", cfg.Name)
	}
	state, _, _, _ := displayStateForSession(ctx, sess)
	return state, nil
}

// SetFullscreen switches the driver-owned display window to or from borderless
// fullscreen while verifying session process ownership.
func (d *Driver) SetFullscreen(ctx context.Context, name string, fullscreen bool) (bool, error) {
	state, err := d.DisplayState(ctx, name)
	if err != nil {
		return false, err
	}
	if err := verifyOwnedDisplayProcess(state.DisplayPID, state.ProcessCreateTime); err != nil {
		return false, err
	}
	pids := []uint32{state.DisplayPID}
	cur := host.IsProcessTreeWindowFullscreen(pids)
	if cur == fullscreen {
		return cur, nil
	}
	return host.ToggleProcessTreeWindowFullscreen(pids)
}

// FocusDisplay brings the driver-owned native display window to the foreground.
func (d *Driver) FocusDisplay(ctx context.Context, name string) error {
	state, err := d.DisplayState(ctx, name)
	if err != nil {
		return err
	}
	if err := verifyOwnedDisplayProcess(state.DisplayPID, state.ProcessCreateTime); err != nil {
		return err
	}
	if !host.FocusProcessTreeWindow([]uint32{state.DisplayPID}) {
		return host.ErrDisplayWindowNotFound
	}
	return nil
}

// RequestGracefulShutdown sends a single-shot ACPI shutdown request without
// silently escalating to a forced kill on timeout.
func (d *Driver) RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error {
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	sess := d.getSession(cfg.Name)
	if sess == nil || !sess.Running() {
		return nil
	}
	if waitTimeout <= 0 {
		waitTimeout = d.opts.ACPIShutdownTimeout
	}
	_, err = sess.client.RequestGracefulShutdown(ctx, waitTimeout)
	return err
}

// ForceStop forcibly terminates name only when expectedSessionGen is non-zero
// and strictly matches the active session generation inside the per-VM lock.
func (d *Driver) ForceStop(ctx context.Context, name string, expectedSessionGen uint64) error {
	if expectedSessionGen == 0 {
		return fmt.Errorf("%w: expected non-zero session generation", driver.ErrSessionGenerationMismatch)
	}
	unlock := d.vmLocks.Lock(name)
	defer unlock()
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	sess := d.getSession(cfg.Name)
	if sess == nil || !sess.Running() {
		return nil
	}
	if sess.SessionGen != expectedSessionGen {
		return fmt.Errorf("%w: got %d, active %d", driver.ErrSessionGenerationMismatch, expectedSessionGen, sess.SessionGen)
	}
	return sess.client.ShutdownForce(ctx, d.opts.ForceShutdownTimeout)
}

// WaitFirstFrame blocks until name presents its first real frame for the
// pinned active session (verified via display.first_frame + display.window_state
// when advertised by the engine, or explicit heuristic fallback), always
// verifying host window visibility and fullscreen layout independently.
func (d *Driver) WaitFirstFrame(ctx context.Context, name string, requireFullscreen bool, timeout time.Duration) (firstframe.Result, error) {
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return firstframe.Result{}, err
	}
	sess := d.getSession(cfg.Name)
	if sess == nil || !sess.Running() {
		return firstframe.Result{}, fmt.Errorf("reims-vmm VM %q is not running", cfg.Name)
	}
	return WaitClientFirstFrame(
		ctx,
		sess.client,
		uint32(sess.client.PID()),
		requireFullscreen,
		timeout,
		func() bool { return sess.Running() && d.getSession(cfg.Name) == sess },
		DefaultHostWindowStateProbe,
	)
}
