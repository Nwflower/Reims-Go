package macosdriver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
)

// syncFyRunGraphicsLocked runs only for a cold FyRun boot under the VM
// operation lock. It never modifies a suspended VM or the migration backup.
func (m FyRunMigrator) syncFyRunGraphicsLocked(ctx context.Context, report MigrationReport) error {
	if report.OpenCoreState != OpenCoreStateNeedsUpgrade {
		return nil
	}
	if !report.OpenCoreStatus.Ready || report.OpenCoreStatus.Classification != opencore.EFIClassStandard || len(report.graphics) == 0 {
		return ErrMigrationBlocked
	}
	return m.upgradeOpenCoreLocked(ctx, report, true)
}

func (m FyRunMigrator) upgradeOpenCoreLocked(ctx context.Context, report MigrationReport, boot bool) error {
	vmDir, ocPath, backupPath := report.VMDir, report.OpenCorePath, report.OpenCoreBackupPath
	if strings.EqualFold(filepath.Clean(ocPath), filepath.Clean(backupPath)) {
		return fmt.Errorf("OpenCore image points at its migration backup")
	}
	upOpts := m.UpgradeOpts
	if !report.OpenCoreStatus.Ready && m.ResolveUpgradeOpts != nil {
		var err error
		upOpts, err = m.ResolveUpgradeOpts(ctx)
		if err != nil {
			return fmt.Errorf("resolve OpenCore upgrade inputs: %w", err)
		}
	}

	upOpts.Graphics = report.graphics
	if boot {
		backupPath = filepath.Join(vmDir, "opencore.pre-graphics"+filepath.Ext(ocPath))
		if strings.EqualFold(filepath.Clean(ocPath), filepath.Clean(backupPath)) {
			return fmt.Errorf("OpenCore image points at its graphics backup")
		}
		if err := atomicWriteFromFile(backupPath, ocPath); err != nil {
			return fmt.Errorf("back up OpenCore before graphics update: %w", err)
		}
	} else if err := ensurePreFyRunBackup(ocPath, backupPath); err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp(vmDir, ".fyrun-oc-upgrade-*")
	if err != nil {
		return fmt.Errorf("create OpenCore staging directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	ocTool := m.openCoreTool()
	rawESP := filepath.Join(tmpDir, "opencore.raw")
	if err := ocTool.Upgrade(ocPath, upOpts, rawESP); err != nil {
		return fmt.Errorf("build upgraded VirtualSMC OpenCore ESP: %w", err)
	}

	stagePath := rawESP
	if strings.EqualFold(filepath.Ext(ocPath), ".qcow2") {
		stagePath = filepath.Join(tmpDir, "opencore.qcow2")
		if err := m.imgTool().Convert(ctx, fyrun.ImgConvertOptions{
			Src:       rawESP,
			Dst:       stagePath,
			SrcFormat: "raw",
			DstFormat: "qcow2",
			Overwrite: true,
		}); err != nil {
			return fmt.Errorf("convert upgraded OpenCore ESP to qcow2: %w", err)
		}
	}

	verified, err := ocTool.Inspect(stagePath)
	if err != nil {
		return fmt.Errorf("re-verify upgraded OpenCore image: %w", err)
	}
	if verified.LegacyWireless {
		return fmt.Errorf("legacy wireless components still present in staged OpenCore")
	}
	if !verified.Ready {
		return fmt.Errorf("upgraded OpenCore image failed VirtualSMC verification: %s", strings.Join(verified.Issues, "; "))
	}

	if len(report.graphics) > 0 {
		if err := verifyGraphics(stagePath, report.graphics); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := atomicWriteFromFile(ocPath, stagePath); err != nil {
		return fmt.Errorf("atomically replace OpenCore image %s: %w", filepath.Base(ocPath), err)
	}
	return nil
}
