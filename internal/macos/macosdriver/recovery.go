package macosdriver

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

func (d *ReimsMacOSDriver) enterRecovery(ctx context.Context, name string) (map[string]any, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	if reims.HasLockedOpenCore(det.Directory) {
		return nil, fmt.Errorf("cannot enter recovery for %q with a locked custom OpenCore image", name)
	}
	running := det.State == "running"
	if running {
		scheduled := startprep.ReadRecoveryMarker(det.Directory) != "on"
		if scheduled {
			startprep.WriteRecoveryMarker(det.Directory, "want")
		}
		return map[string]any{"running": true, "scheduled": scheduled}, nil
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
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	if reims.HasLockedOpenCore(det.Directory) {
		return nil, fmt.Errorf("cannot exit recovery for %q with a locked custom OpenCore image", name)
	}
	if det.HasInstaller {
		if err := c.Eject(ctx, name, io.Discard, io.Discard); err != nil {
			return nil, err
		}
	}
	stripped := reims.StripOfflineHelperArgs(det.ExtraArgs)
	setOpts := reims.SetOpts{Name: name}
	needSet, upgradedNVMe := false, false
	if !det.Network {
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
	return map[string]any{
		"running": running, "upgraded_nvme": upgradedNVMe,
		"installer_ejected": det.HasInstaller, "network_enabled": !det.Network,
		"disk_controller_from": det.DiskController, "recovery_pending": recoveryPending,
	}, nil
}

func (d *ReimsMacOSDriver) replayGuestLang(ctx context.Context, vmDir string) error {
	prep, err := startprep.New(d.getConfig(), func(string) {})
	if err != nil {
		return err
	}
	prep.ReplayGuestLang(ctx, vmDir)
	return nil
}
