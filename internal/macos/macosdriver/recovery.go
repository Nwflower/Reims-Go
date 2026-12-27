package macosdriver

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

type cachedMacOSPhase struct {
	pid          int
	tomlModTime  time.Time
	tomlSize     int64
	hasInstaller bool
}

// resolveRunningPhase avoids spawning `reims-ctl show` on every inventory poll
// when `reims-ctl list --json` omits phase: recovery markers are checked on
// every call, and the installer-attachment probe from `show` is cached per
// running VM directory until its PID or vm.toml stat changes.
func (d *ReimsMacOSDriver) resolveRunningPhase(ctx context.Context, c *reims.Client, it reims.VMListItem) string {
	if startprep.IsRecoveryMarkerActive(it.Dir) {
		return driver.PhaseRecovery
	}
	if it.Phase != "" {
		return it.Phase
	}
	pid := 0
	if it.PID != nil {
		pid = *it.PID
	}
	var tomlInfo os.FileInfo
	if pid > 0 && it.Dir != "" {
		if info, err := os.Stat(filepath.Join(it.Dir, "vm.toml")); err == nil && !info.IsDir() {
			tomlInfo = info
			d.phaseMu.Lock()
			entry, ok := d.phaseCache[it.Dir]
			d.phaseMu.Unlock()
			if ok && entry.pid == pid && entry.tomlSize == info.Size() && entry.tomlModTime.Equal(info.ModTime()) {
				if entry.hasInstaller {
					return driver.PhaseInstaller
				}
				return driver.PhaseNormal
			}
		}
	}
	det, err := c.Show(ctx, it.Name)
	if err != nil {
		return ""
	}
	if tomlInfo != nil {
		d.phaseMu.Lock()
		if d.phaseCache == nil {
			d.phaseCache = make(map[string]cachedMacOSPhase)
		}
		d.phaseCache[it.Dir] = cachedMacOSPhase{
			pid:          pid,
			tomlModTime:  tomlInfo.ModTime(),
			tomlSize:     tomlInfo.Size(),
			hasInstaller: det.HasInstaller,
		}
		d.phaseMu.Unlock()
	}
	return macOSPhase(det)
}

func (d *ReimsMacOSDriver) prunePhaseCache(runningDirs map[string]struct{}) {
	d.phaseMu.Lock()
	for dir := range d.phaseCache {
		if _, ok := runningDirs[dir]; !ok {
			delete(d.phaseCache, dir)
		}
	}
	d.phaseMu.Unlock()
}

func (d *ReimsMacOSDriver) invalidatePhaseCache(dir string) {
	if dir == "" {
		return
	}
	d.phaseMu.Lock()
	delete(d.phaseCache, dir)
	d.phaseMu.Unlock()
}

func (d *ReimsMacOSDriver) enterRecovery(ctx context.Context, name string) (map[string]any, error) {
	c, active, err := d.startClient()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	running := det.State == "running"
	if running {
		scheduled := startprep.ReadRecoveryMarker(det.Directory) != "on"
		if scheduled {
			startprep.WriteRecoveryMarker(det.Directory, "want")
		}
		return map[string]any{"running": true, "scheduled": scheduled}, nil
	}
	if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedOpenCoreAssets, nil); err != nil {
		return nil, err
	}
	if err := c.UpdateOpenCore(ctx, name, true, io.Discard, io.Discard); err != nil {
		return nil, err
	}
	startprep.WriteRecoveryMarker(det.Directory, "on")
	if err := d.replayGuestLang(ctx, det.Directory); err != nil {
		return nil, err
	}
	return map[string]any{"running": false}, nil
}

func (d *ReimsMacOSDriver) finishInstall(ctx context.Context, name string) (map[string]any, error) {
	c, active, err := d.startClient()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	if det.HasInstaller {
		if err := c.Eject(ctx, name, io.Discard, io.Discard); err != nil {
			return nil, err
		}
	}
	stripped := reims.StripProvisionArgs(reims.StripOfflineHelperArgs(det.ExtraArgs))
	setOpts := reims.SetOpts{Name: name}
	needSet, upgradedNVMe := false, false
	if shouldEnableNetworkAfterInstall(det) {
		on := true
		setOpts.Network = &on
		needSet = true
	}
	if det.HasInstaller && strings.EqualFold(det.DiskController, "ahci") {
		setOpts.DiskController = "nvme"
		needSet, upgradedNVMe = true, true
	}
	if stripped != det.ExtraArgs {
		setOpts.ExtraArgs = &stripped
		needSet = true
	}
	if needSet {
		if err := c.Set(ctx, setOpts, io.Discard, io.Discard); err != nil {
			return nil, err
		}
	}
	// Securely wipe REIMSPROV now; if VM is still running and holds a Windows
	// file handle, SecureRemoveProvisionImage records a pending-wipe marker so
	// prepareOfflineHelper finishes the wipe on the next cold start without
	// ever re-attaching the credential image.
	wipeErr := installer.SecureRemoveProvisionImage(det.Directory)
	running := det.State == "running"
	marker := startprep.ReadRecoveryMarker(det.Directory)
	recoveryPending := running && marker == "on"
	if running {
		switch marker {
		case "want":
			startprep.WriteRecoveryMarker(det.Directory, "")
		case "on":
			startprep.WriteRecoveryMarker(det.Directory, "restore")
		}
	} else {
		if marker == "on" || marker == "restore" {
			if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedOpenCoreAssets, nil); err != nil {
				return nil, err
			}
			if err := c.UpdateOpenCore(ctx, name, false, io.Discard, io.Discard); err != nil {
				return nil, fmt.Errorf("restore OpenCore direct boot: %w", err)
			}
			startprep.WriteRecoveryMarker(det.Directory, "")
			if err := d.replayGuestLang(ctx, det.Directory); err != nil {
				return nil, err
			}
		} else if marker != "" {
			startprep.WriteRecoveryMarker(det.Directory, "")
		}
	}
	res := map[string]any{
		"running": running, "upgraded_nvme": upgradedNVMe,
		"installer_ejected": det.HasInstaller, "network_enabled": setOpts.Network != nil,
		"disk_controller_from": det.DiskController, "recovery_pending": recoveryPending,
		"helper_stripped": stripped != det.ExtraArgs,
		"provision_wiped": wipeErr == nil,
	}
	if wipeErr != nil {
		res["provision_wipe_error"] = wipeErr.Error()
	}
	d.invalidatePhaseCache(det.Directory)
	return res, nil
}

func shouldEnableNetworkAfterInstall(det reims.VMDetail) bool {
	if det.Network {
		return false
	}
	rec, _ := reims.ReadNetworkRecord(det.Directory)
	mode := reims.EffectiveNetworkMode(det.Network, det.ExtraArgs, rec)
	// A plugin uplink must stay the guest's only network after install.
	return mode != "bridge" && mode != "custom" && mode != "provider"
}

func (d *ReimsMacOSDriver) replayGuestLang(ctx context.Context, vmDir string) error {
	prep, err := startprep.New(d.getConfig(), func(string) {})
	if err != nil {
		return err
	}
	prep.ReplayGuestLang(ctx, vmDir)
	return nil
}
