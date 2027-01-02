package macosdriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

var _ driver.SuspendDriver = (*ReimsMacOSDriver)(nil)

func (d *ReimsMacOSDriver) vmCapabilities(active rt.Installed, det reims.VMDetail, live *fyrun.RuntimeState) []string {
	caps := d.Capabilities()
	low := strings.ToLower(det.Kind)
	if reims.IsWindowsRawDevicePath(det.DiskPath()) || strings.Contains(low, "arm64") || strings.Contains(low, "aarch64") {
		return caps
	}
	supported := active.Manifest.HasCapability("vm-suspend")
	if d.fyRun {
		if det.State == "suspended" {
			if det.SuspendInfo != nil && active.Manifest.HasCapability(rt.FyRunMacOSCapability) {
				caps = append(caps, driver.CapResume)
			}
			return caps
		}
		supported = d.suspendProbe.supported(active, det.Directory, live)
	}
	if supported {
		caps = append(caps, driver.CapSuspend)
	}
	return caps
}

func enrichSuspendDetail(det *reims.VMDetail) {
	if det != nil && det.State == "stopped" && reims.HasSuspendState(det.Directory) {
		det.State = "suspended"
		if info, err := reims.ReadSuspendInfo(det.Directory); err == nil {
			det.SuspendInfo = info
		}
	}
}

func (d *ReimsMacOSDriver) Suspend(ctx context.Context, req driver.SuspendRequest) (driver.SuspendResult, error) {
	if d.fyRun {
		cur, release, err := d.lockFyVM(ctx, req.Ref.Name, false)
		if err != nil {
			return driver.SuspendResult{}, err
		}
		defer release()
		guard := d.guard()
		st, err := guard.Inspect(cur.Directory)
		if err != nil {
			return driver.SuspendResult{}, err
		}
		if st.LegacyQEMURunning {
			return driver.SuspendResult{}, startprep.ErrLegacyQEMURunning
		}
		if st.Suspended() {
			return driver.SuspendResult{}, startprep.ErrLegacySuspended
		}
		if !st.FyRunRunning {
			return driver.SuspendResult{}, fmt.Errorf("start %s under FyRun before suspending", cur.Name)
		}
		if reims.IsWindowsRawDevicePath(cur.DiskPath()) {
			return driver.SuspendResult{}, errors.New("raw disk suspend is unavailable")
		}
		info, err := guard.FyRun.SuspendVM(ctx, cur.Directory)
		if err != nil {
			return driver.SuspendResult{}, err
		}
		return driver.SuspendResult{VMStateSize: info.VMStateSize, SavedAt: info.CreatedAt}, nil
	}
	c, active, err := d.startClient()
	if err != nil {
		return driver.SuspendResult{}, err
	}
	cur, release, err := startprep.LockVM(ctx, c, req.Ref.Name)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	defer release()
	stdout := req.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	prep, err := startprep.New(d.getConfig(), func(line string) { startLog(stdout, line) })
	if err != nil {
		return driver.SuspendResult{}, err
	}
	prep.Client, prep.Runtime = c, active
	var prog func(qmp.MigrateProgress)
	if req.Progress != nil {
		prog = func(p qmp.MigrateProgress) {
			req.Progress(driver.SuspendProgress{
				Status:      p.Status,
				Transferred: p.Transferred,
				Remaining:   p.Remaining,
				Total:       p.Total,
			})
		}
	}
	info, err := prep.SuspendSnapshot(ctx, cur, prog)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	return driver.SuspendResult{
		VMStateSize: info.VMStateSize,
		SavedAt:     info.CreatedAt,
	}, nil
}

func (d *ReimsMacOSDriver) Resume(ctx context.Context, req driver.ResumeRequest) (driver.StartResult, error) {
	return d.resumeWithHost(ctx, req, host.Inspect)
}

func (d *ReimsMacOSDriver) resumeWithHost(ctx context.Context, req driver.ResumeRequest, inspect func(string) host.Report) (driver.StartResult, error) {
	if d.fyRun {
		return d.startFyRun(ctx, driver.StartRequest{Ref: req.Ref, Stdout: req.Stdout, Stderr: req.Stderr}, true, req.ExtraEnv, inspect)
	}
	c, active, err := d.startClient()
	if err != nil {
		return driver.StartResult{}, err
	}
	cur, release, err := startprep.LockVM(ctx, c, req.Ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	defer release()
	return d.resumeLocked(ctx, c, active, cur, req.ExtraEnv, req.Stdout, req.Stderr, inspect)
}

func (d *ReimsMacOSDriver) resumeLocked(ctx context.Context, c *reims.Client, active rt.Installed, cur reims.VMDetail, extraEnv []string, stdout, stderr io.Writer, inspect func(string) host.Report) (driver.StartResult, error) {
	choice := builtin.StoredGuestChoice(d.getConfig().DataRoot, cur.Name)
	allowed := (choice == nil || *choice) && builtin.GuestToolsAllowed(cur.Directory, cur.ExtraArgs)
	if err := checkResumeMedia(c, active, cur, allowed); err != nil {
		return driver.StartResult{}, err
	}
	releaseDevices, err := c.PrepareDevices(ctx, cur)
	if err != nil {
		return driver.StartResult{}, err
	}
	defer releaseDevices()
	if d.opts.PrepareNetwork != nil {
		releaseNet, err := d.opts.PrepareNetwork(ctx, cur.Name, true)
		if err != nil {
			return driver.StartResult{}, err
		}
		if releaseNet != nil {
			defer releaseNet()
		}
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	cfg := d.getConfig()
	rep := inspect(cfg.DataRoot)
	var qmpAddr string
	if d.opts.ManagedByDesktop && cur.State == "stopped" && reims.HasSuspendState(cur.Directory) && rep.NeedsColdRebootWorkaround {
		sockPath := qmp.RebootSocketPath(cur.Directory, cfg.TempDir(), cur.Name)
		if qmp.HasWin10RebootUnixArgs(cur.ExtraArgs, sockPath) {
			if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
				return driver.StartResult{}, fmt.Errorf("remove stale reboot socket: %w", err)
			}
			qmpAddr = "unix:" + sockPath
		}
	}
	if len(extraEnv) > 0 {
		c.Env = append(c.Env, extraEnv...)
	}
	headless := vmstart.Headless(ctx)
	var nativeAspectLock bool
	if !headless {
		if active.Manifest.HasCapability("display-fixed-mode") &&
			vmstart.UsesFixedGuestMode(cur.Directory, rep.Displays, cur.Borderless, cur.Resolution) {
			c.Env = append(c.Env, "REIMS_VGPU_WINDOW_FIXED_MODE=1")
		}
		nativeAspectLock = prepareWindowAspectLock(c, cur)
		if d.opts.ManagedByDesktop && active.Manifest.HasCapability("client-window-close") {
			c.Env = append(c.Env, vmstart.CloseRequestEnv(cur.Name)...)
		}
	}
	prep, err := startprep.New(cfg, func(line string) { startLog(stdout, line) })
	if err != nil {
		return driver.StartResult{}, err
	}
	prep.Client, prep.Runtime = c, active
	launchArgs := cur.ExtraArgs
	if !d.opts.ManagedByDesktop {
		args, err := reims.ShellArgs(cur.ExtraArgs)
		if err != nil {
			return driver.StartResult{}, err
		}
		if kept, removed := qmp.StripVMRebootArgs(args, qmp.RebootSocketPath(cur.Directory, cfg.TempDir(), cur.Name)); removed {
			launchArgs = reims.JoinShellArgs(kept)
		}
	}
	if cur.State == "stopped" {
		if err := vmstart.ClearNativeAspectLockRuntime(cur.Directory); err != nil {
			return driver.StartResult{}, fmt.Errorf("clear native aspect lock record: %w", err)
		}
	}
	if err := prep.ResumeSnapshot(ctx, cur, launchArgs, rep, stdout, stderr); err != nil {
		return driver.StartResult{}, err
	}
	if nativeAspectLock {
		recordNativeAspectLock(cur.Directory, stderr)
	}
	res := driver.StartResult{NativeWindowAspectLock: nativeAspectLock}
	if qmpAddr != "" {
		res.PostStart = append(res.PostStart, plugin.PostStartAction{
			PluginID: d.opts.OwnerID,
			Kind:     "qmp.watch_cold_reboot",
			Params:   map[string]any{"qmp_addr": qmpAddr},
		})
	}
	return res, nil
}

func (d *ReimsMacOSDriver) DiscardSuspend(ctx context.Context, name string) error {
	if d.fyRun {
		cur, release, err := d.lockFyVM(ctx, name, false)
		if err != nil {
			return err
		}
		defer release()
		guard := d.guard()
		if err = guard.Check(cur.Directory, name, "discarding the FyRun snapshot"); err != nil {
			return err
		}
		if err := guard.FyRun.CheckStopped(cur.Directory); err != nil {
			return err
		}
		return guard.FyRun.DiscardSuspendState(cur.Directory)
	}
	c, err := d.client()
	if err != nil {
		return err
	}
	cur, release, err := startprep.LockVM(ctx, c, name)
	if err != nil {
		return err
	}
	defer release()
	return startprep.DiscardSnapshot(c.Locale, cur)
}

// Resume must preserve the device graph. Validate the sealed paths, including
// removable media outside the VM directory, before preparing any devices.
func checkResumeMedia(c *reims.Client, active rt.Installed, cur reims.VMDetail, allowed bool) error {
	if !reims.HasSuspendState(cur.Directory) {
		return nil
	}
	files, err := reims.ValidateSuspendFiles(cur, active)
	if err != nil {
		return fmt.Errorf("incompatible suspend snapshot: %w", err)
	}
	info, err := reims.ReadSuspendInfo(cur.Directory)
	if err != nil {
		return err
	}
	args, err := reims.ShellArgs(info.ExtraArgs)
	if err != nil {
		return err
	}
	hasTools := reims.HasGuestToolsArgs(info.ExtraArgs)
	if !allowed && (hasTools || reims.StripGuestToolsNetworkArgs(info.ExtraArgs) != reims.JoinShellArgs(args)) {
		return fmt.Errorf("cannot resume: suspended devices require Guest Tools integration, snapshot retained")
	}
	sealed := cur
	sealed.ExtraArgs = info.ExtraArgs
	found := false
	for _, path := range files.Paths {
		tools := hasTools && c.CheckSuspendGuestTools(sealed, path) == nil
		found = found || tools
		tools = tools || strings.EqualFold(filepath.Base(path), cur.Name+"-tools.img")
		if tools || strings.EqualFold(filepath.Base(path), installer.ProvisionImageFilename) {
			var legacy []byte
			if _, err := os.Stat(path + ".policy"); os.IsNotExist(err) {
				legacy, err = readSealedToolsConfig(path, tools)
				if err != nil {
					return fmt.Errorf("cannot verify suspended Guest Tools disk, snapshot retained: %w", err)
				}
			}
			if err := builtin.CheckSuspendedMedia(path, cur.Directory, allowed, tools, legacy); err != nil {
				return fmt.Errorf("cannot resume, snapshot retained: %w", err)
			}
		}
	}
	if hasTools && !found {
		return fmt.Errorf("cannot resume: missing sealed Guest Tools media, snapshot retained")
	}
	return nil
}

// Only called for a sealed path after ValidateSuspendFiles has verified its
// identity. Read the HFS+ root record instead of scanning for token fragments.
func readSealedToolsConfig(path string, tools bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	name := "config"
	if !tools {
		name = "gt-config"
	}
	offset, size, err := installer.FindFileInHFSPlusImage(f, name)
	if err != nil && !tools {
		// A plain REIMSPROV has no gt-config. The normal validator still
		// rejects credential-bearing media without readable configuration.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if offset <= 0 || size <= 0 || size > 16<<10 {
		return nil, fmt.Errorf("invalid Guest Tools config extent")
	}
	data := make([]byte, size)
	_, err = f.ReadAt(data, offset)
	return data, err
}
func (d *ReimsMacOSDriver) stopFyRun(ctx context.Context, name string, force bool) error {
	cur, release, err := d.lockFyVM(ctx, name, false)
	if err != nil {
		return err
	}
	guard := d.guard()
	st, err := guard.Inspect(cur.Directory)
	// Pin the process, not the VM lock, across the ACPI wait. Another
	// client must be able to inspect and stop the very same instance.
	release()
	if err != nil {
		return err
	}
	if st.LegacyQEMURunning {
		return fmt.Errorf("stop %s with the previous runtime: %w", name, startprep.ErrLegacyQEMURunning)
	}
	if !st.FyRunRunning {
		return nil
	}
	return guard.FyRun.StopProcess(ctx, cur.Directory, st.FyRunState, force, time.Duration(cur.StopTimeout)*time.Second)
}

// Keep the start context through both handshakes. Once ready, the VM and
// bridge belong to the supervision session, independent of the RPC caller.
func (d *ReimsMacOSDriver) startFyRun(ctx context.Context, req driver.StartRequest, resume bool, env []string, inspect func(string) host.Report) (driver.StartResult, error) {
	var result driver.StartResult
	if req.Ref.DriverID != d.ID() || req.Ref.Name == "" {
		return result, fmt.Errorf("invalid FyRun VM reference")
	}
	cfg := d.getConfig()
	mgr := fyrun.Manager{Config: &cfg}
	dir, err := d.vmDir(req.Ref.Name)
	if err != nil {
		return result, err
	}
	headless := vmstart.Headless(ctx)
	ready := make(chan error, 1)
	var cleanup, release func()
	finish := func() {
		if release != nil {
			release()
			release = nil
		}
		if cleanup != nil {
			cleanup()
			cleanup = nil
		}
	}
	var started, restoring bool
	sup := fyrun.Supervisor{VMDir: dir, RebootDelay: fyrun.DefaultRebootDelay}
	// LaunchVM has already published state before the handshake. A second
	// disk write after successful resume could fail and kill the restored VM.
	sup.WriteState = func(_ string, value any, _ os.FileMode) error {
		st, live := mgr.InspectRunning(dir)
		if !live || st != value {
			return errors.New("FyRun process changed before supervision")
		}
		return nil
	}
	sup.Launch = func(session context.Context, attempt int) (fyrun.ManagedProcess, error) {
		finish()
		run := session
		if attempt == 1 {
			run = ctx
		}
		cur, unlock, err := d.lockFyVM(run, req.Ref.Name, false)
		if err != nil {
			return nil, err
		}
		release = unlock
		if dir != cur.Directory {
			return nil, fmt.Errorf("VM relocated during launch")
		}
		if err = d.guard().Check(dir, cur.Name, "starting FyRun"); err != nil {
			return nil, err
		}
		if err := mgr.CheckStopped(dir); err != nil {
			return nil, err
		}
		snapshot, err := mgr.InspectSuspendState(dir)
		if err != nil {
			return nil, err
		}
		if resume && attempt == 1 && snapshot == nil {
			return nil, fmt.Errorf("no saved FyRun state for %s", cur.Name)
		}
		if snapshot != nil && attempt > 1 {
			return nil, fmt.Errorf("VM suspended during reboot")
		}
		active, err := d.fyRuntime()
		if err != nil {
			return nil, err
		}
		if err = rt.CheckLaunch(run, cfg, active, req.Stderr); err != nil {
			return nil, err
		}
		releaseDisk, err := d.lockFyDisk(run, cur)
		if err != nil {
			return nil, err
		}
		defer releaseDisk()
		if err = d.prepareFyBoot(run, active, cur, snapshot != nil); err != nil {
			return nil, err
		}
		rep := inspect(cfg.DataRoot)
		prep := startprep.Prep{Runtime: active}
		if err = prep.CheckVirtualization(rep); err != nil {
			return nil, err
		}
		if err = prep.CheckMemory(cur.Memory, rep); err != nil {
			return nil, err
		}
		if snapshot != nil {
			restoring = true
			headless = snapshot.Headless
		} else if !headless && vmstart.SupportsAutoResolution(cur.Graphics) {
			if res, _, enabled := vmstart.ResolveAutoResolution(dir, rep.Displays, cur.Borderless, false); enabled && res != "" {
				cur.Resolution = res
			}
		}
		opts, intent, err := d.fyLaunchOptions(run, req, cur, active, rep, headless)
		if err != nil {
			return nil, err
		}
		cleanup = intent.Cleanup
		opts.Env = append(opts.Env, env...)
		if d.opts.ManagedByDesktop && !headless {
			opts.Env = append(opts.Env, vmstart.CloseRequestEnv(req.Ref.Key())...)
		}
		opts.LoadStatePath, err = mgr.ResumeStatePath(dir)
		if err != nil {
			return nil, err
		}
		child, err := mgr.LaunchVM(run, opts, attempt)
		if err != nil {
			return nil, err
		}

		if pendingProvision(cur) && !cur.HasInstaller && !startprep.IsRecoveryMarkerActive(dir) {
			installer.ClearProvisionStagedMarker(dir)
		}
		return child, nil
	}
	sup.OnStateChange = func(st fyrun.RuntimeState, attempt int) {
		if attempt == 1 {
			if restoring {
				if err := mgr.DiscardSuspendState(dir); err != nil {
					startLog(req.Stderr, "Could not remove consumed FyRun snapshot: "+err.Error())
				}
			}
			started = true
		}
		release()
		release = nil
		if attempt == 1 {
			startLog(req.Stdout, fmt.Sprintf("Started %s under FyRun (PID %d)", req.Ref.Name, st.PID))
			req.Stdout, req.Stderr = nil, nil
			ready <- nil
		}
	}
	go func() {
		res, err := sup.Run(context.WithoutCancel(ctx))
		finish()
		if !started {
			ready <- err
			return
		}
		if err != nil && res.Launches > 0 {
			if log, openErr := os.OpenFile(filepath.Join(dir, "logs", "fyrun.log"), os.O_APPEND|os.O_WRONLY, 0600); openErr == nil {
				_, _ = fmt.Fprintln(log, host.RedactText(err.Error()))
				_ = log.Close()
			}
		}
	}()
	return result, <-ready
}
