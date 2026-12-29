package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/internal/nativemode/cleanlogin"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/reimsos"
)

func cmdFSEProbe(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("fse-probe", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return writeJSON(out, cleanlogin.ProbeWin11FSE())
}

func cmdConsumeOneShot(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("consume-oneshot", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	tokenID := fs.String("token", "", "one-shot token ID to atomically consume")
	entryName := fs.String("entry-name", cleanlogin.DefaultEntryName, "HKCU RunOnce entry name to delete immediately")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dataRoot) == "" || strings.TrimSpace(*tokenID) == "" {
		return errors.New("--data-root and --token are required for consume-oneshot")
	}
	orch := &cleanlogin.EnrollmentOrchestrator{
		Store:      journal.NewStore(*dataRoot),
		TokenStore: &cleanlogin.OneShotStore{DataRoot: *dataRoot},
		Backend:    defaultEnrollmentBackend(),
	}
	rec, err := orch.ConsumeOnRelogon(*entryName, *tokenID)
	if err != nil {
		return err
	}
	return writeJSON(out, map[string]any{
		"consumed":        true,
		"token_id":        rec.TokenID,
		"boot_generation": rec.BootGeneration,
	})
}

// reimsOSPreflightSnapshot is the explicit read-only host snapshot JSON
// consumed by `reimsos-preflight`. Omitted tri-state fields default to
// EvidenceUnknown and strictly fail closed (zero synthetic defaults, P0-1).
type reimsOSPreflightSnapshot struct {
	Volume               reimsos.VolumePolicyInput  `json:"volume"`
	UEFI                 reimsos.UEFIPreflightInput `json:"uefi"`
	RollbackCheckCurrent *uint16                    `json:"rollback_check_current_boot_next,omitempty"`
}

func cmdReimsOSPreflight(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("reimsos-preflight", flag.ContinueOnError)
	diskList := fs.String("disks", "", "comma-separated VM disk paths to verify off system drive (required)")
	snapshotPath := fs.String("snapshot", "", "path to read-only Windows UEFI/volume preflight snapshot JSON (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var diskPaths []string
	for _, part := range strings.Split(*diskList, ",") {
		if p := strings.TrimSpace(part); p != "" {
			diskPaths = append(diskPaths, p)
		}
	}
	if len(diskPaths) == 0 {
		return errors.New("--disks is required (refusing preflight with zero verified VM disks)")
	}
	if strings.TrimSpace(*snapshotPath) == "" {
		return errors.New("--snapshot is required (refusing preflight without explicit read-only UEFI/volume evidence)")
	}
	raw, err := os.ReadFile(*snapshotPath)
	if err != nil {
		return fmt.Errorf("read preflight snapshot: %w", err)
	}
	var snap reimsOSPreflightSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("parse preflight snapshot: %w", err)
	}

	sysVol, err := reimsos.SystemDriveVolumeGUID()
	if err != nil {
		return err
	}
	chain, err := reimsos.VerifyDiskChainOffSystemDrive(diskPaths, sysVol, reimsos.ResolveVolumeGUID)
	if err != nil {
		return err
	}
	if err := reimsos.ValidateDataVolumePolicy(snap.Volume); err != nil {
		return err
	}
	uefiRes, err := reimsos.EvaluateUEFIPreflight(snap.UEFI)
	if err != nil {
		return err
	}

	report := map[string]any{
		"read_only":                true,
		"preflight_passed":         true,
		"system_drive_volume":      sysVol,
		"checked_disk_entries":     len(chain),
		"needs_boot_entry_rebuild": uefiRes.NeedsBootEntryRebuild,
	}
	if snap.RollbackCheckCurrent != nil {
		report["rollback_identity_valid"] = reimsos.CanSafelyRollbackBootNext(
			true,
			*snap.RollbackCheckCurrent,
			snap.UEFI.HasReimsOSBootEntry,
			snap.UEFI.ReimsOSBootEntryID,
		)
	}
	return writeJSON(out, report)
}

func cmdReimsOSMountGuard(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("reimsos-mount-guard", flag.ContinueOnError)
	snapshotPath := fs.String("snapshot", "", "path to ReimsOS initramfs read-only mount-guard evidence JSON (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*snapshotPath) == "" {
		return errors.New("--snapshot is required for reimsos-mount-guard")
	}
	raw, err := os.ReadFile(*snapshotPath)
	if err != nil {
		return fmt.Errorf("read mount-guard snapshot: %w", err)
	}
	var guard reimsos.MountGuardInput
	if err := json.Unmarshal(raw, &guard); err != nil {
		return fmt.Errorf("parse mount-guard snapshot: %w", err)
	}
	if err := reimsos.ValidateReimsOSMountGuard(guard); err != nil {
		return err
	}
	return writeJSON(out, map[string]any{
		"read_only":          true,
		"rw_upgrade_allowed": true,
		"handoff_nonce":      guard.HandoffNonce,
	})
}
