package macosdriver

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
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

func (d *ReimsMacOSDriver) vmCapabilities(active rt.Installed, kind string, rawDisk bool) []string {
	caps := d.Capabilities()
	low := strings.ToLower(kind)
	if !rawDisk && active.Manifest.HasCapability("vm-suspend") && !strings.Contains(low, "arm64") && !strings.Contains(low, "aarch64") {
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
