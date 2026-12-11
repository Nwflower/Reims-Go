package app

// Finishing an offline install ejects the attached installer and re-enables
// guest networking (`reims-ctl create --help`, upstream 3731afd).

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

// isRecoveryModeActive reports whether d has an installer attached or an
// active/scheduled OpenCore boot-picker marker ("on" or "want").
func isRecoveryModeActive(d reims.VMDetail) bool {
	if d.HasInstaller {
		return true
	}
	return isRecoveryMarkerActive(d.Directory)
}

func isRecoveryMarkerActive(vmDir string) bool {
	return startprep.IsRecoveryMarkerActive(vmDir)
}

func (a *App) pickCachedRecoveryInstaller() (string, error) {
	ic, err := a.installerClient()
	if err != nil {
		return "", err
	}
	items, err := ic.ListCached()
	if err != nil {
		return "", err
	}
	// ListCached sorts ascending by name; walk in reverse so newer versions win.
	// Prefer complete offline installers, then online installers, then other .img/.dmg.
	for _, wantKind := range []string{"offline", "online", "other"} {
		for i := len(items) - 1; i >= 0; i-- {
			it := items[i]
			if it.Partial || it.Kind != wantKind {
				continue
			}
			lower := strings.ToLower(it.Name)
			if wantKind == "other" && !strings.HasSuffix(lower, ".img") && !strings.HasSuffix(lower, ".dmg") {
				continue
			}
			return it.Path, nil
		}
	}
	return "", nil
}

// EnterRecovery routes the macOS recovery action through the lifecycle service.
func (a *App) EnterRecovery(name string) error {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return err
	}
	raw, err := svc.InvokeAction(context.Background(), driver.NewVMRef("", name), "enter_recovery", nil)
	if err != nil {
		return err
	}
	result, _ := raw.(map[string]any)
	running, _ := result["running"].(bool)
	if running {
		scheduled, _ := result["scheduled"].(bool)
		if scheduled {
			a.mu.Lock()
			a.vm.pendingChanges[vmKey(name)] = append(a.vm.pendingChanges[vmKey(name)], PendingChange{Field: "recovery", From: "off", To: "on"})
			a.mu.Unlock()
		}
		a.emitVMLog(name, "Recovery mode scheduled for "+name+": OpenCore boot picker will open on next start")
	} else {
		a.emitVMLog(name, "Recovery mode enabled for "+name+" (pick Recovery in OpenCore boot menu)")
	}
	a.wakePoll()
	a.emitStateChanged()
	return nil
}

// AttachInstaller attaches an installer/recovery image to the VM for its next
// start (`reims-ctl insert NAME PATH`). When installerPath is empty, the newest
// complete cached installer in the installers directory is used. Returns the
// attached file's base name.
func (a *App) AttachInstaller(name, installerPath string) (string, error) {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return "", err
	}
	c, err := a.client()
	if err != nil {
		return "", err
	}
	d, err := c.Show(a.baseCtx(), name)
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(installerPath)
	if path == "" {
		path, err = a.pickCachedRecoveryInstaller()
		if err != nil {
			return "", err
		}
		if path == "" {
			return "", errors.New("no cached installer image found")
		}
	}
	ctx := context.Background()

	base := filepath.Base(path)
	a.emitVMLog(name, "Attaching installer image to "+name+": "+base)
	err = a.withComputerUseVM(ctx, d.Directory, func(operationCtx context.Context) error {
		_, invokeErr := svc.InvokeAction(operationCtx, driver.NewVMRef("", name), "insert", map[string]any{"path": path})
		return invokeErr
	})
	if err != nil {
		return "", err
	}
	if c.IsRunning(ctx, d) {
		a.mu.Lock()
		a.vm.pendingChanges[vmKey(name)] = append(a.vm.pendingChanges[vmKey(name)], PendingChange{
			Field: "installer",
			From:  "ejected",
			To:    "attached",
		})
		a.mu.Unlock()
	}
	a.emitStateChanged()
	return base, nil
}

// DownloadAndAttachOnlineRecovery downloads Apple's ~1 GB online recovery image
// (`reims-util online-installer`) in a background task and attaches it to the
// VM via `reims-ctl insert` as soon as it finishes.
func (a *App) DownloadAndAttachOnlineRecovery(name, version string) (string, error) {
	ic, err := a.installerClient()
	if err != nil {
		return "", err
	}
	if _, err := a.GetVMDetail(name); err != nil {
		return "", err
	}
	for _, t := range a.tasks.mgr.list() {
		if t.Kind == "recovery-download" && t.Status == TaskRunning && t.Subject == name {
			return t.ID, nil
		}
	}
	v := strings.TrimSpace(version)
	if v == "" {
		v = "latest"
	}
	a.ensureTaskEmitter()
	base := a.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	id := a.tasks.mgr.start("recovery-download", name, name, cancel)
	a.emitVMLog(name, "Downloading Apple online recovery image (~1 GB) for "+name+"...")
	go func() {
		defer cancel()
		res, err := a.ensureInstallerForTask(ctx, id, "recovery-download", name, "online", v, func(dlCtx context.Context, onUpdate func(installer.Update)) (*installer.Result, error) {
			return ic.DownloadOnline(dlCtx, v, onUpdate)
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				a.emitVMLog(name, "Online recovery download paused; starting again continues where it stopped")
				a.tasks.mgr.finish(id, "", context.Canceled)
			} else {
				a.emitVMLog(name, "Online recovery download error: "+err.Error())
				a.tasks.mgr.finish(id, "", err)
			}
			return
		}
		a.tasks.mgr.update(id, installer.Update{
			Kind:    installer.KindStep,
			Step:    "attaching online recovery image",
			Message: "attaching online recovery image",
			Percent: -1,
		})
		attached, err := a.AttachInstaller(name, res.Image)
		if err != nil {
			a.emitVMLog(name, "Failed to attach online recovery image: "+err.Error())
			a.tasks.mgr.finish(id, "", err)
			return
		}
		a.emitVMLog(name, "Online recovery image attached: "+attached)
		a.tasks.mgr.finish(id, attached, nil)
	}()
	return id, nil
}

// applyFinishInstallResult mirrors driver finish_install deferred changes into
// App.pendingChanges, clears any stale provision-ready milestone, and records
// recovery-exit and wipe-warning logs consistently for GUI, CLI, and Host API.
func (a *App) applyFinishInstallResult(driverID, name string, result map[string]any) {
	running, _ := result["running"].(bool)
	if running {
		var diffs []PendingChange
		if value, _ := result["installer_ejected"].(bool); value {
			diffs = append(diffs, PendingChange{Field: "installer", From: "attached", To: "ejected"})
		}
		if value, _ := result["network_enabled"].(bool); value {
			diffs = append(diffs, PendingChange{Field: "network", From: "off", To: "on"})
		}
		if value, _ := result["upgraded_nvme"].(bool); value {
			from, _ := result["disk_controller_from"].(string)
			if from == "" {
				from = "ahci"
			}
			diffs = append(diffs, PendingChange{Field: "disk_controller", From: from, To: "nvme"})
		}
		if value, _ := result["recovery_pending"].(bool); value {
			diffs = append(diffs, PendingChange{Field: "recovery", From: "on", To: "off"})
		}
		if len(diffs) > 0 {
			a.mu.Lock()
			a.vm.pendingChanges[vmKeyForDriver(driverID, name)] = append(a.vm.pendingChanges[vmKeyForDriver(driverID, name)], diffs...)
			a.mu.Unlock()
		}
	}
	if wiped, ok := result["provision_wiped"].(bool); ok && !wiped {
		if detail, _ := result["provision_wipe_error"].(string); detail != "" {
			a.emitVMLog(name, "Warning: could not remove offline provisioning disk (REIMSPROV) while running; scheduled wipe for next start: "+detail)
		}
	}
	a.clearTelemetryMilestone(vmKeyForDriver(driverID, name), "serial:provision_ready")
	a.emitVMLog(name, "Exited recovery mode")
}

// FinishInstall exits recovery through the owning driver and mirrors deferred
// changes into the existing App pending-change model.
func (a *App) FinishInstall(name string) error {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return err
	}
	vm, err := a.resolveVMInfo("", name)
	if err != nil {
		return err
	}
	var raw any
	err = a.withComputerUseVM(context.Background(), vm.Directory, func(ctx context.Context) error {
		var invokeErr error
		raw, invokeErr = svc.InvokeAction(ctx, vm.Ref(), "finish_install", nil)
		return invokeErr
	})
	if err != nil {
		return err
	}
	result, _ := raw.(map[string]any)
	a.applyFinishInstallResult(vm.DriverID, name, result)
	a.wakePoll()
	a.emitStateChanged()
	return nil
}

// UpgradeDiskToNVMe switches an existing installed VM from legacy SATA/AHCI to
// NVMe via `reims-ctl set --disk-controller nvme` (applies at next start if running).
func (a *App) UpgradeDiskToNVMe(name string) error {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	d, err := c.Show(a.baseCtx(), name)
	if err != nil {
		return err
	}
	if d.HasInstaller {
		return errors.New("exit recovery mode (eject installer) before switching disk controller")
	}
	if strings.EqualFold(d.DiskController, "nvme") {
		return nil
	}
	ctx := context.Background()
	a.emitVMLog(name, "Upgrading disk controller for "+name+" to NVMe...")
	if _, err = svc.InvokeAction(ctx, driver.NewVMRef("", name), "upgrade_nvme", nil); err != nil {
		return err
	}
	if c.IsRunning(ctx, d) {
		a.mu.Lock()
		a.vm.pendingChanges[vmKey(name)] = append(a.vm.pendingChanges[vmKey(name)], PendingChange{
			Field: "disk_controller",
			From:  d.DiskController,
			To:    "nvme",
		})
		a.mu.Unlock()
	}
	a.emitStateChanged()
	return nil
}
