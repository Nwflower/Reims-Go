package reimsos

import (
	"errors"
	"fmt"
	"strings"
)

// EvidenceState models tri-state security evidence so missing/failed probes
// (zero value EvidenceUnknown) ALWAYS fail closed rather than collapsing into
// a false "safe" boolean (P1-5).
type EvidenceState string

const (
	EvidenceUnknown EvidenceState = ""
	EvidenceTrue    EvidenceState = "true"
	EvidenceFalse   EvidenceState = "false"
)

// VolumeFilesystem identifies the data partition filesystem type.
type VolumeFilesystem string

const (
	FSNTFS  VolumeFilesystem = "ntfs"
	FSExFAT VolumeFilesystem = "exfat"
	FSLUKS2 VolumeFilesystem = "luks2"
	FSFAT32 VolumeFilesystem = "fat32"
)

// BitLockerProtector classifies Windows BitLocker key protectors on a data volume.
type BitLockerProtector string

const (
	ProtectorNone             BitLockerProtector = "none"
	ProtectorPassword         BitLockerProtector = "password"
	ProtectorRecoveryPassword BitLockerProtector = "recovery_password"
	ProtectorTPMOnly          BitLockerProtector = "tpm_only"
	ProtectorExternalKey      BitLockerProtector = "external_key"
)

var (
	ErrThirdPartyCAUntrusted = errors.New("Secure Boot is enabled but Microsoft 3rd-party UEFI CA trust is missing or unknown")
	// ErrEvidenceUnknown indicates a required security probe failed or omitted evidence.
	ErrEvidenceUnknown = errors.New("required ReimsOS security evidence is unknown or unverified")
	// ErrUnsupportedFilesystem indicates a filesystem explicitly disabled in ReimsOS v1 (LUKS2, exFAT, etc.).
	ErrUnsupportedFilesystem = errors.New("unsupported ReimsOS v1 data volume filesystem (only independent NTFS is allowed)")
	// ErrUnsupportedBitLockerProtector indicates BitLocker lacks a Password or RecoveryPassword protector (v1.5 §5.3).
	ErrUnsupportedBitLockerProtector = errors.New("BitLocker data volume requires a Password or RecoveryPassword protector in ReimsOS v1")
	// ErrEncryptedSystemDriveS4Guard indicates Windows system drive encryption (or unknown encryption state) prevents independent S4 proof (v1.5 §5.2).
	ErrEncryptedSystemDriveS4Guard = errors.New("Windows system drive encryption is active or unknown; ReimsOS v1 refuses rw NTFS mount without independent S4 non-hibernation proof")
	// ErrUEFIRequired indicates legacy BIOS or unavailable/unverified UEFI firmware.
	ErrUEFIRequired = errors.New("verified UEFI firmware is required for ReimsOS BootNext handoff")
	// ErrDefaultBootNotWindows indicates BootOrder default path is not confirmed to return to Windows Boot Manager (v1.5 §3).
	ErrDefaultBootNotWindows = errors.New("cannot confirm Windows Boot Manager as default BootOrder return path")
	// ErrThirdPartyBootNextConflict indicates another program already queued a BootNext entry (or BootNext state is unknown) (v1.5 §3).
	ErrThirdPartyBootNextConflict = errors.New("existing third-party or unverified BootNext entry detected; refusing to overwrite")
	// ErrShimTrustChainInvalid indicates shim/mmx version, paths, DEFAULT_LOADER filename, or signature chain failed verification (v1.5 §2.1).
	ErrShimTrustChainInvalid = errors.New("shim/MokManager/stage-2 loader trust chain verification failed")
	// ErrBitLockerAckRequired indicates user has not acknowledged BitLocker recovery key backup before UEFI mutation (v1.5 §4).
	ErrBitLockerAckRequired = errors.New("explicit BitLocker recovery key backup confirmation is required before UEFI BootNext configuration")
	// ErrHandoffReplay indicates handoff.json nonce <= ReimsOSLastConsumedNonce (v1.5 §2.1).
	ErrHandoffReplay = errors.New("replayed or stale ReimsOS handoff nonce rejected")
	// ErrUnsafeS4OrDirtyNTFS indicates active/unknown hibernation or dirty/unverified NTFS volume state (v1.5 §5.2).
	ErrUnsafeS4OrDirtyNTFS = errors.New("Windows S4 hibernation active/unknown or NTFS volume dirty/unverified; refusing rw mount")
	// ErrBootIdentityMismatch indicates BootCurrent or handoff Volume GUID does not match expected ReimsOS target.
	ErrBootIdentityMismatch = errors.New("ReimsOS boot entry or handoff volume GUID mismatch")
)

// VolumePolicyInput describes the target data partition and system drive state
// collected during Windows-side ReimsOS Preflight. All tri-state fields default
// to EvidenceUnknown and fail closed.
type VolumePolicyInput struct {
	Filesystem              VolumeFilesystem     `json:"filesystem"`
	DataVolumeBitLocker     EvidenceState        `json:"data_volume_bitlocker"`
	BitLockerProtectors     []BitLockerProtector `json:"bitlocker_protectors,omitempty"`
	SystemDriveEncrypted    EvidenceState        `json:"system_drive_encrypted"`
	EnforceSingleDataVolume bool                 `json:"enforce_single_data_volume,omitempty"`
}

// ValidateDataVolumePolicy enforces v1.5 §2.1, §5.2, and §5.3 filesystem,
// BitLocker protector, and encrypted-system-drive S4 guards.
func ValidateDataVolumePolicy(in VolumePolicyInput) error {
	if in.SystemDriveEncrypted != EvidenceFalse {
		return fmt.Errorf("%w: system_drive_encrypted=%q", ErrEncryptedSystemDriveS4Guard, in.SystemDriveEncrypted)
	}
	switch VolumeFilesystem(strings.ToLower(strings.TrimSpace(string(in.Filesystem)))) {
	case FSNTFS:
	default:
		return fmt.Errorf("%w: got %q", ErrUnsupportedFilesystem, in.Filesystem)
	}
	switch in.DataVolumeBitLocker {
	case EvidenceFalse:
		return nil
	case EvidenceTrue:
		for _, p := range in.BitLockerProtectors {
			if p == ProtectorPassword || p == ProtectorRecoveryPassword {
				return nil
			}
		}
		return ErrUnsupportedBitLockerProtector
	default:
		return fmt.Errorf("%w: data_volume_bitlocker=%q", ErrEvidenceUnknown, in.DataVolumeBitLocker)
	}
}

// UEFIPreflightInput captures verified read-only UEFI boot manager, BootNext
// ownership, Boot#### identity, and shim/mmx/stage-2 trust chain evidence.
type UEFIPreflightInput struct {
	UEFIEnabled                       EvidenceState `json:"uefi_enabled"`
	SecureBootEnabled                 EvidenceState `json:"secure_boot_enabled"`
	ThirdPartyUEFICATrusted           EvidenceState `json:"third_party_uefi_ca_trusted"`
	WindowsDefaultBootOrder           EvidenceState `json:"windows_default_boot_order"`
	HasExistingBootNext               EvidenceState `json:"has_existing_boot_next"`
	ExistingBootNextID                uint16        `json:"existing_boot_next_id"`
	BootNextOwnedByReimsOS            EvidenceState `json:"boot_next_owned_by_reimsos"`
	HasReimsOSBootEntry               bool          `json:"has_reimsos_boot_entry"`
	ReimsOSBootEntryID                uint16        `json:"reimsos_boot_entry_id"`
	ReimsOSBootEntryDevicePathMatches bool          `json:"reimsos_boot_entry_device_path_matches"`
	ExpectedLoadOptionSHA256          string        `json:"expected_load_option_sha256,omitempty"`
	ReimsOSShimFingerprintMatches     bool          `json:"reimsos_shim_fingerprint_matches"`
	ShimVersion                       string        `json:"shim_version"`
	MokManagerVersion                 string        `json:"mok_manager_version"`
	ShimPath                          string        `json:"shim_path"`
	MokManagerPath                    string        `json:"mok_manager_path"`
	Stage2Path                        string        `json:"stage2_path"`
	ShimDefaultLoaderName             string        `json:"shim_default_loader_name"`
	DeployedStage2Name                string        `json:"deployed_stage2_name"`
	SignatureChainVerified            EvidenceState `json:"signature_chain_verified"`
	AnyBitLockerActive                EvidenceState `json:"any_bitlocker_active"`
	BitLockerRecoveryKeyAck           bool          `json:"bitlocker_recovery_key_ack"`
}

// UEFIPreflightResult summarizes read-only preflight gating decisions.
type UEFIPreflightResult struct {
	Allowed               bool `json:"allowed"`
	NeedsBootEntryRebuild bool `json:"needs_boot_entry_rebuild"`
}

// EvaluateUEFIPreflight validates v1.5 §2.1, §3, and §4 read-only UEFI gates
// without performing any NVRAM writes. Unknown evidence always fails closed,
// Boot0000 is treated as a valid 16-bit UEFI Boot#### ID, and BootNext
// ownership requires explicit BootNextOwnedByReimsOS == EvidenceTrue (never
// numeric ID equality alone).
func EvaluateUEFIPreflight(in UEFIPreflightInput) (UEFIPreflightResult, error) {
	if in.UEFIEnabled != EvidenceTrue {
		return UEFIPreflightResult{}, fmt.Errorf("%w: uefi_enabled=%q", ErrUEFIRequired, in.UEFIEnabled)
	}
	if in.WindowsDefaultBootOrder != EvidenceTrue {
		return UEFIPreflightResult{}, fmt.Errorf("%w: windows_default_boot_order=%q", ErrDefaultBootNotWindows, in.WindowsDefaultBootOrder)
	}
	switch in.SecureBootEnabled {
	case EvidenceTrue:
		if in.ThirdPartyUEFICATrusted != EvidenceTrue {
			return UEFIPreflightResult{}, ErrThirdPartyCAUntrusted
		}
		if in.SignatureChainVerified != EvidenceTrue {
			return UEFIPreflightResult{}, fmt.Errorf("%w: signature chain unverified under Secure Boot", ErrShimTrustChainInvalid)
		}
	case EvidenceFalse:
	default:
		return UEFIPreflightResult{}, fmt.Errorf("%w: secure_boot_enabled=%q", ErrEvidenceUnknown, in.SecureBootEnabled)
	}

	switch in.HasExistingBootNext {
	case EvidenceFalse:
	case EvidenceTrue:
		// Explicit ownership proof required even if ExistingBootNextID == ReimsOSBootEntryID!
		if in.BootNextOwnedByReimsOS != EvidenceTrue || !in.HasReimsOSBootEntry || in.ExistingBootNextID != in.ReimsOSBootEntryID {
			return UEFIPreflightResult{}, fmt.Errorf("%w: BootNext=%04X owned=%q", ErrThirdPartyBootNextConflict, in.ExistingBootNextID, in.BootNextOwnedByReimsOS)
		}
	default:
		return UEFIPreflightResult{}, fmt.Errorf("%w: has_existing_boot_next=%q", ErrThirdPartyBootNextConflict, in.HasExistingBootNext)
	}

	shimVer := strings.TrimSpace(in.ShimVersion)
	mmVer := strings.TrimSpace(in.MokManagerVersion)
	if shimVer == "" || mmVer == "" || shimVer != mmVer {
		return UEFIPreflightResult{}, fmt.Errorf("%w: shim version %q != MokManager version %q", ErrShimTrustChainInvalid, in.ShimVersion, in.MokManagerVersion)
	}
	if strings.TrimSpace(in.ShimPath) == "" || strings.TrimSpace(in.MokManagerPath) == "" || strings.TrimSpace(in.Stage2Path) == "" {
		return UEFIPreflightResult{}, fmt.Errorf("%w: shim, MokManager, and stage-2 loader paths are all required", ErrShimTrustChainInvalid)
	}
	shimLoader := strings.ToLower(strings.TrimSpace(in.ShimDefaultLoaderName))
	stage2 := strings.ToLower(strings.TrimSpace(in.DeployedStage2Name))
	if shimLoader == "" || stage2 == "" || shimLoader != stage2 {
		return UEFIPreflightResult{}, fmt.Errorf("%w: shim expects %q, deployed %q", ErrShimTrustChainInvalid, in.ShimDefaultLoaderName, in.DeployedStage2Name)
	}

	switch in.AnyBitLockerActive {
	case EvidenceFalse:
	case EvidenceTrue:
		if !in.BitLockerRecoveryKeyAck {
			return UEFIPreflightResult{}, ErrBitLockerAckRequired
		}
	default:
		return UEFIPreflightResult{}, fmt.Errorf("%w: any_bitlocker_active=%q", ErrEvidenceUnknown, in.AnyBitLockerActive)
	}

	entryValid := in.HasReimsOSBootEntry && in.ReimsOSBootEntryDevicePathMatches && in.ReimsOSShimFingerprintMatches
	return UEFIPreflightResult{
		Allowed:               true,
		NeedsBootEntryRebuild: !entryValid,
	}, nil
}

// CanSafelyRollbackBootNext compares presence and numeric IDs only, including
// Boot0000. Deletion requires BootNextTransaction.Rollback with a live receipt.
func CanSafelyRollbackBootNext(hasBootNext bool, currentBootNextID uint16, hasOurEntry bool, ourBootEntryID uint16) bool {
	return hasBootNext && hasOurEntry && currentBootNextID == ourBootEntryID
}

// MountGuardInput models the three independent evidences evaluated in ReimsOS
// initramfs Phase A + Phase B BEFORE committing ReimsOSLastConsumedNonce and
// upgrading the independent NTFS partition to read-write (v1.5 §2.1 & §5.2).
// Every tri-state field defaults to EvidenceUnknown and fails closed.
type MountGuardInput struct {
	HasBootCurrent         bool          `json:"has_boot_current"`
	BootCurrentID          uint16        `json:"boot_current_id"`
	HasExpectedBootID      bool          `json:"has_expected_boot_id"`
	ExpectedReimsOSBootID  uint16        `json:"expected_reimsos_boot_id"`
	HandoffVolumeGUID      string        `json:"handoff_volume_guid"`
	TargetVolumeGUID       string        `json:"target_volume_guid"`
	HandoffNonce           uint64        `json:"handoff_nonce"`
	LastConsumedNonceKnown EvidenceState `json:"last_consumed_nonce_known"`
	LastConsumedNonce      uint64        `json:"last_consumed_nonce"`
	SystemDriveEncrypted   EvidenceState `json:"system_drive_encrypted"`
	HiberfilActive         EvidenceState `json:"hiberfil_active"`
	NTFSDirty              EvidenceState `json:"ntfs_dirty"`
	NTFSLogFileClean       EvidenceState `json:"ntfs_logfile_clean"`
}

// ValidateReimsOSMountGuard enforces strict separation of the three evidences
// (BootCurrent identity, monotonic anti-replay nonce, and independent S4/NTFS
// cleanliness) with tri-state fail-closed semantics before allowing rw upgrade.
func ValidateReimsOSMountGuard(in MountGuardInput) error {
	if !in.HasBootCurrent || !in.HasExpectedBootID || in.BootCurrentID != in.ExpectedReimsOSBootID {
		return fmt.Errorf("%w: has_current=%v BootCurrent=%04X has_expected=%v want=%04X",
			ErrBootIdentityMismatch, in.HasBootCurrent, in.BootCurrentID, in.HasExpectedBootID, in.ExpectedReimsOSBootID)
	}
	wantVol := normalizeVolume(in.TargetVolumeGUID)
	gotVol := normalizeVolume(in.HandoffVolumeGUID)
	if wantVol == "" || gotVol != wantVol {
		return fmt.Errorf("%w: handoff vol=%q target=%q", ErrBootIdentityMismatch, in.HandoffVolumeGUID, in.TargetVolumeGUID)
	}
	// Legacy snapshots include the trusted positive counter but no presence bit.
	// Zero needs explicit attestation, and a negative attestation always wins.
	if in.LastConsumedNonceKnown != EvidenceTrue &&
		!(in.LastConsumedNonceKnown == EvidenceUnknown && in.LastConsumedNonce > 0) {
		return fmt.Errorf("%w: last_consumed_nonce_known=%q", ErrEvidenceUnknown, in.LastConsumedNonceKnown)
	}
	if in.HandoffNonce == 0 || in.HandoffNonce <= in.LastConsumedNonce {
		return fmt.Errorf("%w: nonce=%d <= last_consumed=%d", ErrHandoffReplay, in.HandoffNonce, in.LastConsumedNonce)
	}
	if in.SystemDriveEncrypted != EvidenceFalse {
		return fmt.Errorf("%w: system_drive_encrypted=%q", ErrEncryptedSystemDriveS4Guard, in.SystemDriveEncrypted)
	}
	if in.HiberfilActive != EvidenceFalse || in.NTFSDirty != EvidenceFalse || in.NTFSLogFileClean != EvidenceTrue {
		return fmt.Errorf("%w: hiberfil=%q dirty=%q logfile_clean=%q",
			ErrUnsafeS4OrDirtyNTFS, in.HiberfilActive, in.NTFSDirty, in.NTFSLogFileClean)
	}
	return nil
}
