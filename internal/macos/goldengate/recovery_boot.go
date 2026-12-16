package goldengate

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func randomUpperUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08X-%04X-%04X-%04X-%012X", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func buildRecoveryConfigPlist(sampleXML []byte) ([]byte, error) {
	root, err := parsePlistXML(sampleXML)
	if err != nil {
		return nil, err
	}
	clearWarningKeys(root)
	clearStandardArrays(root)

	devAdd := root.getDict("DeviceProperties").getDict("Add")
	*devAdd = *plistDict()
	pci := plistDict()
	pci.set("built-in", plistData([]byte{0x01}))
	devAdd.set("PciRoot(0x0)/Pci(0x3,0x0)", pci)
	root.getDict("DeviceProperties").set("Delete", plistDict())

	bQuirks := root.getDict("Booter").getDict("Quirks")
	bQuirks.set("EnableWriteUnprotector", plistBool(false))
	bQuirks.set("RebuildAppleMemoryMap", plistBool(true))
	bQuirks.set("SyncRuntimePermissions", plistBool(true))

	kernel := root.getDict("Kernel")
	kernel.getDict("Emulate").set("DummyPowerManagement", plistBool(true))
	kQuirks := kernel.getDict("Quirks")
	kQuirks.set("AppleXcpmExtraMsrs", plistBool(true))
	kQuirks.set("DisableLinkeditJettison", plistBool(false))
	kQuirks.set("ForceSecureBootScheme", plistBool(false))
	kernel.set("Add", plistArray(
		kextPlistEntry("Lilu.kext", "Contents/MacOS/Lilu", "", "", "Lilu"),
		kextPlistEntry("VirtualSMC.kext", "Contents/MacOS/VirtualSMC", "", "", "VirtualSMC"),
	))

	misc := root.getDict("Misc")
	mBoot := misc.getDict("Boot")
	mBoot.set("ShowPicker", plistBool(false))
	mBoot.set("Timeout", plistInt(0))
	mBoot.set("HideAuxiliary", plistBool(false))
	mBoot.set("PollAppleHotKeys", plistBool(true))
	mBoot.set("PickerMode", plistString("Builtin"))

	mDebug := misc.getDict("Debug")
	mDebug.set("AppleDebug", plistBool(false))
	mDebug.set("ApplePanic", plistBool(true))
	mDebug.set("DisableWatchDog", plistBool(true))
	mDebug.set("Target", plistInt(0))

	mSec := misc.getDict("Security")
	mSec.set("AllowSetDefault", plistBool(true))
	mSec.set("DmgLoading", plistString("Any"))
	mSec.set("ScanPolicy", plistInt(0))
	mSec.set("SecureBootModel", plistString("Disabled"))
	mSec.set("Vault", plistString("Optional"))

	const appleGUID = "7C436110-AB2A-4BBB-A880-FE41995C9F82"
	nvAdd := root.getDict("NVRAM").getDict("Add").getDict(appleGUID)
	nvAdd.set("boot-args", plistString("-v keepsyms=1 serial=3 debug=0x108 -no_compat_check amfi_get_out_of_my_way=1"))
	nvAdd.set("csr-active-config", plistData([]byte{0x03, 0x00, 0x00, 0x00}))
	nvAdd.set("prev-lang:kbd", plistData([]byte("en:252")))
	nvAdd.set("run-efi-updater", plistString("No"))

	nvDel := root.getDict("NVRAM").getDict("Delete").getArray(appleGUID)
	nvDel.array = []*plistNode{plistString("boot-args"), plistString("prev-lang:kbd")}

	gen := root.getDict("PlatformInfo").getDict("Generic")
	gen.set("SystemProductName", plistString("iMac20,1"))
	gen.set("SystemUUID", plistString(randomUpperUUID()))
	gen.set("ROM", plistData([]byte("\x02REIMS")))
	gen.set("AdviseFeatures", plistBool(true))
	gen.set("MaxBIOSVersion", plistBool(true))

	uefi := root.getDict("UEFI")
	apfs := uefi.getDict("APFS")
	apfs.set("EnableJumpstart", plistBool(true))
	apfs.set("HideVerbose", plistBool(true))
	apfs.set("MinDate", plistInt(0))
	apfs.set("MinVersion", plistInt(0))

	uefi.set("Drivers", plistArray(
		driverPlistEntry("OpenRuntime.efi", "OpenRuntime"),
		driverPlistEntry("OpenPartitionDxe.efi", "Apple partition map support"),
		driverPlistEntry("HfsPlus.efi", "HFS+ driver"),
	))
	uefi.getDict("Output").set("Resolution", plistString("1280x800"))
	uQuirks := uefi.getDict("Quirks")
	uQuirks.set("ReleaseUsbOwnership", plistBool(true))
	uQuirks.set("UnblockFsConnect", plistBool(false))

	return encodePlistXML(root), nil
}

func prepareRecoveryBootImage(ctx context.Context, cacheDir, workDir string, onStep func(string)) (string, error) {
	client := newDownloadClient()
	if onStep != nil {
		onStep("Fetching Apple BaseSystem Recovery image")
	}
	dmgPath, clPath, err := installer.EnsureBaseSystemRecovery(ctx, filepath.Join(cacheDir, "recovery"), pinnedBoardID, nil)
	if err != nil {
		return "", err
	}
	if onStep != nil {
		onStep("Preparing Recovery OpenCore EFI")
	}
	ocZip, err := ensurePinnedFile(ctx, client, cacheDir, pinnedOpenCore108, nil)
	if err != nil {
		return "", err
	}
	hfsEFI, err := ensurePinnedFile(ctx, client, cacheDir, pinnedHfsPlus, nil)
	if err != nil {
		return "", err
	}
	liluZip, err := ensurePinnedFile(ctx, client, cacheDir, pinnedLilu, nil)
	if err != nil {
		return "", err
	}
	vsmcZip, err := ensurePinnedFile(ctx, client, cacheDir, pinnedVirtualSMC, nil)
	if err != nil {
		return "", err
	}

	stage := filepath.Join(workDir, "recovery-esp-src")
	_ = os.RemoveAll(stage)
	for _, rel := range []string{"EFI/BOOT", "EFI/OC/Drivers", "EFI/OC/Kexts", "com.apple.recovery.boot"} {
		if err := os.MkdirAll(filepath.Join(stage, filepath.FromSlash(rel)), 0o755); err != nil {
			return "", err
		}
	}

	zf, err := zip.OpenReader(ocZip)
	if err != nil {
		return "", err
	}
	defer zf.Close()

	for _, cp := range []struct{ src, dst string }{
		{"X64/EFI/BOOT/BOOTx64.efi", "EFI/BOOT/BOOTx64.efi"},
		{"X64/EFI/OC/OpenCore.efi", "EFI/OC/OpenCore.efi"},
		{"X64/EFI/OC/Drivers/OpenRuntime.efi", "EFI/OC/Drivers/OpenRuntime.efi"},
		{"X64/EFI/OC/Drivers/OpenPartitionDxe.efi", "EFI/OC/Drivers/OpenPartitionDxe.efi"},
	} {
		data, err := readZipMember(zf, cp.src)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(stage, filepath.FromSlash(cp.dst)), data, 0o644); err != nil {
			return "", err
		}
	}
	sampleXML, err := readZipMember(zf, "Docs/Sample.plist", "Docs/SampleCustom.plist", "X64/Docs/Sample.plist", "X64/Docs/SampleCustom.plist")
	if err != nil {
		return "", err
	}
	cfgBytes, err := buildRecoveryConfigPlist(sampleXML)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "EFI", "BOOT", ".contentVisibility"), []byte("Disabled"), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "EFI", "OC", "config.plist"), cfgBytes, 0o644); err != nil {
		return "", err
	}
	if err := copyRegularFile(hfsEFI, filepath.Join(stage, "EFI", "OC", "Drivers", "HfsPlus.efi")); err != nil {
		return "", err
	}
	kextsDir := filepath.Join(stage, "EFI", "OC", "Kexts")
	if err := extractKextFromZip(liluZip, "Lilu", kextsDir); err != nil {
		return "", err
	}
	if err := extractKextFromZip(vsmcZip, "VirtualSMC", kextsDir); err != nil {
		return "", err
	}
	if err := copyRegularFile(dmgPath, filepath.Join(stage, "com.apple.recovery.boot", "BaseSystem.dmg")); err != nil {
		return "", err
	}
	if err := copyRegularFile(clPath, filepath.Join(stage, "com.apple.recovery.boot", "BaseSystem.chunklist")); err != nil {
		return "", err
	}

	imgPath := filepath.Join(workDir, "recovery-boot.img")
	if err := diskfs.BuildGPTFAT32(stage, imgPath, "RECOVERY", 64<<20); err != nil {
		return "", err
	}
	_ = os.RemoveAll(stage)
	return imgPath, nil
}
