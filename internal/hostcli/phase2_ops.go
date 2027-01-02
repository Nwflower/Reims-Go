package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/cleanlogin"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/linuxhost"
	"github.com/Nwflower/reims-go/internal/nativemode/reimsos"
)

func cmdLinuxProbe(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("linux-probe", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := &linuxhost.Session{}
	comp, compErr := s.ProbeCompositor()
	vt, vtErr := (linuxhost.SystemSeat{}).ActiveVT(ctx)
	res := map[string]any{
		"read_only":            true,
		"compositor_available": compErr == nil,
		"compositor_path":      comp.Path,
		"compositor_license":   comp.License,
		"active_vt":            vt,
	}
	if compErr != nil {
		res["compositor_error"] = compErr.Error()
	}
	if vtErr != nil {
		res["seat_error"] = vtErr.Error()
	}
	return writeJSON(out, res)
}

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
	snapshotPath := fs.String("snapshot", "", "read-only evidence JSON (with --probe-host only deployment evidence and acknowledgements are used)")
	probe := fs.Bool("probe-host", false, "read Windows firmware, power and volume evidence without modifying the host")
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
	var snap struct {
		reimsOSPreflightSnapshot
		Policies map[string]reimsos.VolumePolicyInput `json:"volume_policies"`
	}
	if strings.TrimSpace(*snapshotPath) != "" {
		raw, err := os.ReadFile(*snapshotPath)
		if err != nil {
			return fmt.Errorf("read preflight snapshot: %w", err)
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return fmt.Errorf("parse preflight snapshot: %w", err)
		}
	} else if !*probe {
		return errors.New("--snapshot or --probe-host is required")
	}

	sysVol, err := reimsos.SystemDriveVolumeGUID()
	if err != nil {
		return err
	}
	chain, err := reimsos.VerifyDiskChainOffSystemDrive(diskPaths, sysVol, nil)
	if err != nil {
		return err
	}
	report := map[string]any{
		"read_only":            true,
		"preflight_passed":     false,
		"system_drive_volume":  sysVol,
		"checked_disk_entries": len(chain),
	}
	var probeErr error
	if *probe {
		var host reimsos.HostProbe
		host, probeErr = reimsos.ProbeHost(sysVol, chain, snap.UEFI)
		snap.UEFI, snap.Policies = host.UEFI, host.Policies
		report["host"] = host
	} else if snap.Policies == nil {
		// Legacy snapshots attest only the first volume, never its other ancestors.
		snap.Policies = map[string]reimsos.VolumePolicyInput{chain[0].VolumeGUID: snap.Volume}
	}
	for id, policy := range snap.Policies {
		policy.EnforceSingleDataVolume = true
		snap.Policies[id] = policy
	}
	result, gateErr := reimsos.EvaluatePreflightBundle(chain, snap.Policies, snap.UEFI)
	if err := errors.Join(probeErr, gateErr); err != nil {
		if *probe {
			return errors.Join(err, writeJSON(out, report))
		}
		return err
	}
	report["preflight_passed"] = true
	report["needs_boot_entry_rebuild"] = result.NeedsBootEntryRebuild
	if !*probe {
		snap.reportRollbackComparison(report)
	}
	return writeJSON(out, report)
}

func (snap reimsOSPreflightSnapshot) reportRollbackComparison(report map[string]any) {
	if snap.RollbackCheckCurrent == nil {
		return
	}
	report["rollback_authorization_requires_tx_receipt"] = true
	report["rollback_identity_valid"] = reimsos.CanSafelyRollbackBootNext(
		true, *snap.RollbackCheckCurrent, snap.UEFI.HasReimsOSBootEntry, snap.UEFI.ReimsOSBootEntryID,
	)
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
		"read_only":                     true,
		"eligible_for_nonce_commit":     true,
		"phase_c_nonce_commit_required": true,
		"rw_upgrade_allowed":            true,
		"handoff_nonce":                 guard.HandoffNonce,
	})
}
