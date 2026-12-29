package reimsos

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeQCOW2(t *testing.T, path, backing string, version uint32) {
	t.Helper()
	buf := make([]byte, 128+len(backing))
	binary.BigEndian.PutUint32(buf[0:4], qcow2Magic)
	binary.BigEndian.PutUint32(buf[4:8], version)
	if version == 3 {
		binary.BigEndian.PutUint32(buf[100:104], 104)
	}
	if backing != "" {
		binary.BigEndian.PutUint64(buf[8:16], 128)
		binary.BigEndian.PutUint32(buf[16:20], uint32(len(backing)))
		copy(buf[128:], []byte(backing))
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("writeFakeQCOW2(%s): %v", path, err)
	}
}

func TestVerifyDiskChainSystemDriveCyclesVHDXMalformedQCOW2AndReparseFailClosed(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	overlay := filepath.Join(dir, "overlay.qcow2")
	writeFakeQCOW2(t, base, "", 3)
	writeFakeQCOW2(t, overlay, base, 3)

	const sysVol = `\\?\volume{sys-drive}\`
	const dataVol = `\\?\volume{data-drive}\`

	// 1. Overlay on dataVol whose QCOW2 backing file is on sysVol MUST be rejected!
	_, err := VerifyDiskChainOffSystemDrive([]string{overlay}, sysVol, func(f *os.File) (string, error) {
		if strings.EqualFold(filepath.Clean(f.Name()), filepath.Clean(base)) {
			return sysVol, nil
		}
		return dataVol, nil
	})
	if !errors.Is(err, ErrDiskOnSystemDrive) {
		t.Fatalf("backing file on system drive = %v, want ErrDiskOnSystemDrive", err)
	}

	// 2. Both overlay and base on independent dataVol -> PASS with 2 chain entries!
	entries, err := VerifyDiskChainOffSystemDrive([]string{overlay}, sysVol, func(*os.File) (string, error) {
		return dataVol, nil
	})
	if err != nil || len(entries) != 2 {
		t.Fatalf("clean backing chain = (%+v, %v), want 2 entries", entries, err)
	}

	// 3. Cyclic QCOW2 backing chain MUST fail closed!
	cycA := filepath.Join(dir, "cyc-a.qcow2")
	cycB := filepath.Join(dir, "cyc-b.qcow2")
	writeFakeQCOW2(t, cycA, cycB, 3)
	writeFakeQCOW2(t, cycB, cycA, 3)
	if _, err := VerifyDiskChainOffSystemDrive([]string{cycA}, sysVol, func(*os.File) (string, error) {
		return dataVol, nil
	}); !errors.Is(err, ErrBackingChainCycle) {
		t.Fatalf("cyclic backing chain = %v, want ErrBackingChainCycle", err)
	}

	// 4. Truncated QCOW2 (<72 bytes) & bad version (v1) MUST fail closed (P2-2)!
	trunc := filepath.Join(dir, "trunc.qcow2")
	_ = os.WriteFile(trunc, []byte("QFI\xfb\x00\x00\x00\x03short"), 0o644)
	if _, err := VerifyDiskChainOffSystemDrive([]string{trunc}, sysVol, func(*os.File) (string, error) { return dataVol, nil }); !errors.Is(err, ErrMalformedDiskImage) {
		t.Fatalf("truncated qcow2 = %v, want ErrMalformedDiskImage", err)
	}
	badVer := filepath.Join(dir, "v1.qcow2")
	writeFakeQCOW2(t, badVer, "", 1)
	if _, err := VerifyDiskChainOffSystemDrive([]string{badVer}, sysVol, func(*os.File) (string, error) { return dataVol, nil }); !errors.Is(err, ErrMalformedDiskImage) {
		t.Fatalf("qcow2 v1 = %v, want ErrMalformedDiskImage", err)
	}

	// 5. VHDX image MUST fail closed (differencing parent chain unverified in v1, P1-6)!
	vhdx := filepath.Join(dir, "diff.vhdx")
	_ = os.WriteFile(vhdx, append([]byte("vhdxfile"), make([]byte, 128)...), 0o644)
	if _, err := VerifyDiskChainOffSystemDrive([]string{vhdx}, sysVol, func(*os.File) (string, error) { return dataVol, nil }); !errors.Is(err, ErrUnsupportedVHDXImage) {
		t.Fatalf("vhdx = %v, want ErrUnsupportedVHDXImage", err)
	}

	// 6. Unresolvable/missing path (simulating broken reparse/symlink) MUST fail closed in ResolveVolumeGUID (P1-6)!
	if _, err := ResolveVolumeGUID(filepath.Join(dir, "nonexistent-target.raw")); err == nil {
		t.Fatal("ResolveVolumeGUID must fail closed when EvalSymlinks fails")
	}

	// 7. Real OS SystemDriveVolumeGUID probe succeeds on host.
	if vol, err := SystemDriveVolumeGUID(); err != nil || vol == "" {
		t.Fatalf("SystemDriveVolumeGUID = (%q, %v)", vol, err)
	}
}

func TestReimsOSVolumePolicyUEFIPreflightBoot0000AndTriStateMountGuard(t *testing.T) {
	// 1. Unknown tri-state volume fields MUST fail closed!
	if err := ValidateDataVolumePolicy(VolumePolicyInput{Filesystem: FSNTFS}); !errors.Is(err, ErrEncryptedSystemDriveS4Guard) {
		t.Fatalf("zero-value SystemDriveEncrypted = %v, want ErrEncryptedSystemDriveS4Guard", err)
	}
	if err := ValidateDataVolumePolicy(VolumePolicyInput{Filesystem: FSNTFS, SystemDriveEncrypted: EvidenceFalse}); !errors.Is(err, ErrEvidenceUnknown) {
		t.Fatalf("zero-value DataVolumeBitLocker = %v, want ErrEvidenceUnknown", err)
	}
	if err := ValidateDataVolumePolicy(VolumePolicyInput{Filesystem: FSLUKS2, SystemDriveEncrypted: EvidenceFalse, DataVolumeBitLocker: EvidenceFalse}); !errors.Is(err, ErrUnsupportedFilesystem) {
		t.Fatalf("LUKS2 = %v, want ErrUnsupportedFilesystem", err)
	}
	if err := ValidateDataVolumePolicy(VolumePolicyInput{Filesystem: FSExFAT, SystemDriveEncrypted: EvidenceFalse, DataVolumeBitLocker: EvidenceFalse}); !errors.Is(err, ErrUnsupportedFilesystem) {
		t.Fatalf("exFAT = %v, want ErrUnsupportedFilesystem", err)
	}
	if err := ValidateDataVolumePolicy(VolumePolicyInput{
		Filesystem:           FSNTFS,
		SystemDriveEncrypted: EvidenceFalse,
		DataVolumeBitLocker:  EvidenceTrue,
		BitLockerProtectors:  []BitLockerProtector{ProtectorTPMOnly},
	}); !errors.Is(err, ErrUnsupportedBitLockerProtector) {
		t.Fatalf("TPM-only BitLocker = %v, want ErrUnsupportedBitLockerProtector", err)
	}
	if err := ValidateDataVolumePolicy(VolumePolicyInput{
		Filesystem:           FSNTFS,
		SystemDriveEncrypted: EvidenceFalse,
		DataVolumeBitLocker:  EvidenceTrue,
		BitLockerProtectors:  []BitLockerProtector{ProtectorRecoveryPassword},
	}); err != nil {
		t.Fatalf("NTFS + RecoveryPassword BitLocker = %v, want nil", err)
	}

	// 2. UEFI Preflight: Boot0000 valid, stale fingerprint triggers rebuild, third-party SAME ID rejected, shim/mmx mismatch rejected!
	baseUEFI := UEFIPreflightInput{
		UEFIEnabled:                       EvidenceTrue,
		SecureBootEnabled:                 EvidenceTrue,
		ThirdPartyUEFICATrusted:           EvidenceTrue,
		WindowsDefaultBootOrder:           EvidenceTrue,
		HasExistingBootNext:               EvidenceFalse,
		HasReimsOSBootEntry:               true,
		ReimsOSBootEntryID:                0x0000, // valid Boot0000!
		ReimsOSBootEntryDevicePathMatches: true,
		ReimsOSShimFingerprintMatches:     true,
		ShimVersion:                       "15.8",
		MokManagerVersion:                 "15.8",
		ShimPath:                          `\EFI\ReimsOS\shimx64.efi`,
		MokManagerPath:                    `\EFI\ReimsOS\mmx64.efi`,
		Stage2Path:                        `\EFI\ReimsOS\grubx64.efi`,
		ShimDefaultLoaderName:             "grubx64.efi",
		DeployedStage2Name:                "grubx64.efi",
		SignatureChainVerified:            EvidenceTrue,
		AnyBitLockerActive:                EvidenceFalse,
	}
	res, err := EvaluateUEFIPreflight(baseUEFI)
	if err != nil || !res.Allowed || res.NeedsBootEntryRebuild {
		t.Fatalf("valid Boot0000 preflight = (%+v, %v), want allowed + no rebuild", res, err)
	}

	// Stale device path or shim fingerprint triggers NeedsBootEntryRebuild!
	staleFP := baseUEFI
	staleFP.ReimsOSShimFingerprintMatches = false
	res, err = EvaluateUEFIPreflight(staleFP)
	if err != nil || !res.Allowed || !res.NeedsBootEntryRebuild {
		t.Fatalf("stale shim fingerprint = (%+v, %v), want NeedsBootEntryRebuild=true", res, err)
	}

	// Third-party BootNext with the SAME numeric ID (Boot0000) MUST still be rejected when BootNextOwnedByReimsOS != EvidenceTrue!
	sameIDThirdParty := baseUEFI
	sameIDThirdParty.HasExistingBootNext = EvidenceTrue
	sameIDThirdParty.ExistingBootNextID = 0x0000
	sameIDThirdParty.BootNextOwnedByReimsOS = EvidenceFalse
	if _, err := EvaluateUEFIPreflight(sameIDThirdParty); !errors.Is(err, ErrThirdPartyBootNextConflict) {
		t.Fatalf("third-party BootNext same ID = %v, want ErrThirdPartyBootNextConflict", err)
	}

	// Shim vs MokManager version mismatch MUST fail closed!
	verMismatch := baseUEFI
	verMismatch.MokManagerVersion = "15.7"
	if _, err := EvaluateUEFIPreflight(verMismatch); !errors.Is(err, ErrShimTrustChainInvalid) {
		t.Fatalf("shim/mmx version mismatch = %v, want ErrShimTrustChainInvalid", err)
	}

	// Boot0000 rollback verification succeeds cleanly.
	if !CanSafelyRollbackBootNext(true, 0x0000, true, 0x0000) {
		t.Fatal("Boot0000 matching rollback should be allowed")
	}
	if CanSafelyRollbackBootNext(true, 0x0001, true, 0x0000) {
		t.Fatal("mismatched BootNext MUST NOT be deleted")
	}

	// 3. Tri-state Mount Guard: zero/unknown evidence MUST fail closed; Boot0000 valid!
	validMount := MountGuardInput{
		HasBootCurrent:        true,
		BootCurrentID:         0x0000,
		HasExpectedBootID:     true,
		ExpectedReimsOSBootID: 0x0000,
		HandoffVolumeGUID:     `\\?\volume{data}\`,
		TargetVolumeGUID:      `\\?\volume{data}\`,
		HandoffNonce:          42,
		LastConsumedNonce:     41,
		SystemDriveEncrypted:  EvidenceFalse,
		HiberfilActive:        EvidenceFalse,
		NTFSDirty:             EvidenceFalse,
		NTFSLogFileClean:      EvidenceTrue,
	}
	if err := ValidateReimsOSMountGuard(validMount); err != nil {
		t.Fatalf("valid Boot0000 mount guard = %v", err)
	}
	for name, mutate := range map[string]func(*MountGuardInput){
		"unknown_sys_enc":      func(m *MountGuardInput) { m.SystemDriveEncrypted = EvidenceUnknown },
		"unknown_hiberfil":     func(m *MountGuardInput) { m.HiberfilActive = EvidenceUnknown },
		"unknown_ntfs_dirty":   func(m *MountGuardInput) { m.NTFSDirty = EvidenceUnknown },
		"unknown_logfile":      func(m *MountGuardInput) { m.NTFSLogFileClean = EvidenceUnknown },
		"replayed_nonce":       func(m *MountGuardInput) { m.HandoffNonce = 41 },
		"missing_boot_current": func(m *MountGuardInput) { m.HasBootCurrent = false },
	} {
		m := validMount
		mutate(&m)
		if err := ValidateReimsOSMountGuard(m); err == nil {
			t.Fatalf("mount guard case %q unexpectedly passed", name)
		}
	}
}
