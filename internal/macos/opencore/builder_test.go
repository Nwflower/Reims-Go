package opencore

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

func writeMockKextBundle(t *testing.T, parentDir, bundleName, identifier, executable string, libs []string) string {
	t.Helper()
	dir := filepath.Join(parentDir, bundleName)
	contents := filepath.Join(dir, "Contents")
	if err := os.MkdirAll(contents, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", contents, err)
	}
	info := newDictNode()
	info.set("CFBundleIdentifier", newStringNode(identifier))
	if executable != "" {
		info.set("CFBundleExecutable", newStringNode(executable))
	}
	if len(libs) > 0 {
		ld := newDictNode()
		for _, lib := range libs {
			ld.set(lib, newStringNode("1.0.0"))
		}
		info.set("OSBundleLibraries", ld)
	}
	plistBytes, err := marshalPlistDoc(info)
	if err != nil {
		t.Fatalf("marshal Info.plist: %v", err)
	}
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), plistBytes, 0o644); err != nil {
		t.Fatalf("write Info.plist: %v", err)
	}
	if executable != "" {
		macOSDir := filepath.Join(contents, "MacOS")
		if err := os.MkdirAll(macOSDir, 0o755); err != nil {
			t.Fatalf("mkdir MacOS: %v", err)
		}
		payload := append([]byte{0xcf, 0xfa, 0xed, 0xfe}, []byte("kext-"+bundleName)...)
		if err := os.WriteFile(filepath.Join(macOSDir, executable), payload, 0o644); err != nil {
			t.Fatalf("write executable: %v", err)
		}
	}
	return dir
}

func writeMockOpenCoreDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string][]byte{
		"X64/EFI/BOOT/BOOTx64.efi":                []byte("BOOTX64"),
		"X64/EFI/BOOT/.contentFlavour":            []byte("OpenCore"),
		"X64/EFI/OC/OpenCore.efi":                 []byte("OPENCORE"),
		"X64/EFI/OC/Drivers/OpenRuntime.efi":      []byte("OpenRuntime"),
		"X64/EFI/OC/Drivers/OpenHfsPlus.efi":      []byte("OpenHfsPlus"),
		"X64/EFI/OC/Drivers/OpenCanopy.efi":       []byte("OpenCanopy"),
		"X64/EFI/OC/Drivers/AudioDxe.efi":         []byte("AudioDxe"),
		"X64/EFI/OC/Drivers/OpenPartitionDxe.efi": []byte("OpenPartitionDxe"),
		"X64/EFI/OC/Drivers/ResetNvramEntry.efi":  []byte("ResetNvramEntry"),
	}
	for rel, data := range files {
		dst := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	return root
}

func writeMockZip(t *testing.T, zipPath string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
}

func TestBuildSSDTECUSBXChecksumAndEncoding(t *testing.T) {
	tbl := BuildSSDTECUSBX()
	if string(tbl[0:4]) != "SSDT" {
		t.Fatalf("signature = %q, want SSDT", string(tbl[0:4]))
	}
	if int(binary.LittleEndian.Uint32(tbl[4:8])) != len(tbl) {
		t.Fatalf("header length = %d, want %d", binary.LittleEndian.Uint32(tbl[4:8]), len(tbl))
	}
	var sum byte
	for _, b := range tbl {
		sum += b
	}
	if sum != 0 {
		t.Fatalf("ACPI checksum sum = %#x, want 0", sum)
	}
	wantEC, _ := hex.DecodeString("5b823045435f5f085f4849440d414349443030303100141b5f53544100a0105f4f53490d44617277696e00a40a0fa103a400")
	if !bytes.Contains(tbl, wantEC) {
		t.Fatalf("SSDT-EC-USBX does not contain expected iasl EC device AML sequence")
	}
}

func TestBuildESPConfigStructureOrderAndPreservation(t *testing.T) {
	ocDir := writeMockOpenCoreDir(t)
	kextRoot := t.TempDir()
	liluDir := writeMockKextBundle(t, kextRoot, "Lilu.kext", "as.vit9696.Lilu", "Lilu", nil)
	vsmcDir := writeMockKextBundle(t, kextRoot, "VirtualSMC.kext", "as.vit9696.VirtualSMC", "VirtualSMC", []string{"as.vit9696.Lilu"})
	graftDir := writeMockKextBundle(t, kextRoot, "Graft.kext", "ai.aneesiqbal.graft", "Graft", []string{"as.vit9696.Lilu"})
	gfxDir := writeMockKextBundle(t, kextRoot, "ReimsGraphics.kext", "ai.aneesiqbal.ReimsGraphics", "ReimsGraphics", nil)
	gateDir := writeMockKextBundle(t, kextRoot, "RgfxGate.kext", "ai.aneesiqbal.RgfxGate", "", []string{"ai.aneesiqbal.graft"})

	keySupport := true
	pointerSupport := true
	pollHotKeys := true
	id, err := GenerateSMBIOS("iMac20,1")
	if err != nil {
		t.Fatalf("GenerateSMBIOS: %v", err)
	}
	id.ROM = "02:11:22:33:44:55"

	dst := filepath.Join(t.TempDir(), "opencore.img")
	opts := BuildOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ExtraKexts: []KextSpec{
			{Path: graftDir, MinKernel: "24.0.0", MaxKernel: "25.99.99"},
			{Path: gfxDir, MinKernel: "25.0.0"},
			{Path: gateDir, MaxKernel: "25.99.99"},
		},
		SMBIOS:          id,
		GuestLang:       "zh-Hans:252",
		SIPEnabled:      false,
		ShowPicker:      true,
		PickerTimeout:   7,
		GraphicalPicker: true,
		BootArgs:        "keepsyms=1 -v",
		HideVM:          true,
		PrebootInput: PrebootInputConfig{
			KeySupport:       &keySupport,
			KeySupportMode:   "Auto",
			PointerSupport:   &pointerSupport,
			PollAppleHotKeys: &pollHotKeys,
			Drivers: []PrebootDriver{
				{Path: "ReimsTablet.efi", LoadEarly: true, Data: []byte("reims-tablet-efi")},
			},
		},
		ImageSizeMiB: 48,
	}

	var asm ESPAssembler
	if err := asm.Build(opts, dst); err != nil {
		t.Fatalf("BuildESP: %v", err)
	}

	cfgBytes, err := ReadConfigPlist(dst)
	if err != nil {
		t.Fatalf("ReadConfigPlist: %v", err)
	}
	root, err := parsePlistDoc(cfgBytes)
	if err != nil {
		t.Fatalf("parsePlistDoc: %v", err)
	}

	// Verify exact kext load order: Lilu < VirtualSMC < Graft < ReimsGraphics < RgfxGate.
	kAdd := root.lookupPath("Kernel", "Add")
	if kAdd == nil || len(kAdd.arr) != 5 {
		t.Fatalf("Kernel > Add len = %v, want 5", kAdd)
	}
	wantBundles := []struct {
		bundle, exe, minK, maxK string
	}{
		{"Lilu.kext", "Contents/MacOS/Lilu", "", ""},
		{"VirtualSMC.kext", "Contents/MacOS/VirtualSMC", "", ""},
		{"Graft.kext", "Contents/MacOS/Graft", "24.0.0", "25.99.99"},
		{"ReimsGraphics.kext", "Contents/MacOS/ReimsGraphics", "25.0.0", ""},
		{"RgfxGate.kext", "", "", "25.99.99"},
	}
	for i, want := range wantBundles {
		item := kAdd.arr[i]
		gotB, _ := item.get("BundlePath").asString()
		gotExe, _ := item.get("ExecutablePath").asString()
		gotMin, _ := item.get("MinKernel").asString()
		gotMax, _ := item.get("MaxKernel").asString()
		gotEn, _ := item.get("Enabled").asBool()
		if gotB != want.bundle || gotExe != want.exe || gotMin != want.minK || gotMax != want.maxK || !gotEn {
			t.Fatalf("Kernel > Add[%d] = (%q, %q, %q, %q, en=%v), want %+v", i, gotB, gotExe, gotMin, gotMax, gotEn, want)
		}
	}

	// Verify SMBIOS via existing ReadSMBIOS reader.
	gotSMBIOS, ok := ReadSMBIOS(cfgBytes)
	if !ok {
		t.Fatal("ReadSMBIOS returned false")
	}
	if gotSMBIOS != id {
		t.Fatalf("SMBIOS mismatch:\n got: %+v\nwant: %+v", gotSMBIOS, id)
	}

	// Verify language via existing ReadPrevLang reader.
	gotLang, ok := ReadPrevLang(cfgBytes)
	if !ok || gotLang != "zh-Hans:252" {
		t.Fatalf("ReadPrevLang = (%q, %v), want (zh-Hans:252, true)", gotLang, ok)
	}

	// Verify SIP disabled (0x67), boot-args, Picker, FileVault preboot input, HideVM patches.
	csr, _ := root.lookupPath("NVRAM", "Add", AppleNVRAMGUID, "csr-active-config").asData()
	if len(csr) != 4 || binary.LittleEndian.Uint32(csr) != 0x67 {
		t.Fatalf("csr-active-config = %x, want 0x67", csr)
	}
	if args, _ := root.lookupPath("NVRAM", "Add", AppleNVRAMGUID, "boot-args").asString(); args != "keepsyms=1 -v" {
		t.Fatalf("boot-args = %q", args)
	}
	if sp, _ := root.lookupPath("Misc", "Boot", "ShowPicker").asBool(); !sp {
		t.Fatal("expected ShowPicker=true")
	}
	if to, _ := root.lookupPath("Misc", "Boot", "Timeout").asInt(); to != 7 {
		t.Fatalf("Timeout = %d, want 7", to)
	}
	if pm, _ := root.lookupPath("Misc", "Boot", "PickerMode").asString(); pm != "External" {
		t.Fatalf("PickerMode = %q, want External", pm)
	}
	if ks, _ := root.lookupPath("UEFI", "Input", "KeySupport").asBool(); !ks {
		t.Fatal("expected KeySupport=true")
	}
	if ps, _ := root.lookupPath("UEFI", "Input", "PointerSupport").asBool(); !ps {
		t.Fatal("expected PointerSupport=true")
	}
	if phk, _ := root.lookupPath("Misc", "Boot", "PollAppleHotKeys").asBool(); !phk {
		t.Fatal("expected PollAppleHotKeys=true")
	}
	if kp := root.lookupPath("Kernel", "Patch"); kp == nil || len(kp.arr) != 2 {
		t.Fatalf("expected 2 HideVM kernel patches, got %v", kp)
	}

	// Offline inspection must classify as standard and Ready.
	status, err := asm.Inspect(dst)
	if err != nil {
		t.Fatalf("InspectVirtualSMC: %v", err)
	}
	if status.Classification != EFIClassStandard || !status.Ready || !status.OrderValid || status.CanAutoUpgrade {
		t.Fatalf("unexpected VirtualSMCStatus: %+v", status)
	}
	if status.LiluIndex != 0 || status.VirtualSMCIndex != 1 {
		t.Fatalf("indices = (%d, %d), want (0, 1)", status.LiluIndex, status.VirtualSMCIndex)
	}
}

func TestBuildESPValidationErrors(t *testing.T) {
	ocDir := writeMockOpenCoreDir(t)
	kextRoot := t.TempDir()
	liluDir := writeMockKextBundle(t, kextRoot, "Lilu.kext", "as.vit9696.Lilu", "Lilu", nil)
	vsmcDir := writeMockKextBundle(t, kextRoot, "VirtualSMC.kext", "as.vit9696.VirtualSMC", "VirtualSMC", []string{"as.vit9696.Lilu"})
	depA := writeMockKextBundle(t, kextRoot, "DepA.kext", "org.reims.DepA", "DepA", []string{"org.reims.DepB"})
	depB := writeMockKextBundle(t, kextRoot, "DepB.kext", "org.reims.DepB", "DepB", nil)

	dst := filepath.Join(t.TempDir(), "out.img")
	// VirtualSMC without Lilu must fail.
	if err := BuildESP(BuildOptions{OpenCoreDir: ocDir, VirtualSMCKextPath: vsmcDir}, dst); err == nil {
		t.Fatal("expected error when VirtualSMC is provided without Lilu")
	}
	// Wrong OSBundleLibraries dependency order must fail.
	if err := BuildESP(BuildOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ExtraKexts:         []KextSpec{{Path: depA}, {Path: depB}},
	}, dst); err == nil {
		t.Fatal("expected dependency order error when DepA precedes DepB")
	}
	// Invalid MinKernel > MaxKernel must fail.
	if err := BuildESP(BuildOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ExtraKexts:         []KextSpec{{Path: depB, MinKernel: "25.6.0", MaxKernel: "25.4.0"}},
	}, dst); err == nil {
		t.Fatal("expected error when MinKernel > MaxKernel")
	}
}

func TestBuildESPFromZipsAndRawFAT32Inspect(t *testing.T) {
	tmp := t.TempDir()
	ocZip := filepath.Join(tmp, "OpenCore.zip")
	writeMockZip(t, ocZip, map[string][]byte{
		"X64/EFI/BOOT/BOOTx64.efi":           []byte("BOOTX64"),
		"X64/EFI/OC/OpenCore.efi":            []byte("OPENCORE"),
		"X64/EFI/OC/Drivers/OpenRuntime.efi": []byte("OpenRuntime"),
		"X64/EFI/OC/Drivers/OpenHfsPlus.efi": []byte("OpenHfsPlus"),
		"X64/EFI/OC/Drivers/OpenCanopy.efi":  []byte("OpenCanopy"),
	})
	resZip := filepath.Join(tmp, "OcBinaryData.zip")
	writeMockZip(t, resZip, map[string][]byte{
		"OcBinaryData-abc/Resources/Audio/OCEFIAudio_VoiceOver_Boot.mp3":         []byte("chime"),
		"OcBinaryData-abc/Resources/Image/Acidanthera/GoldenGate/HardDrive.icns": []byte("icon"),
		"OcBinaryData-abc/Resources/Image/Acidanthera/Syrah/HardDrive.icns":      []byte("ignored-theme"),
	})

	kextRoot := t.TempDir()
	liluDir := writeMockKextBundle(t, kextRoot, "Lilu.kext", "as.vit9696.Lilu", "Lilu", nil)
	vsmcDir := writeMockKextBundle(t, kextRoot, "VirtualSMC.kext", "as.vit9696.VirtualSMC", "VirtualSMC", []string{"as.vit9696.Lilu"})

	dst := filepath.Join(tmp, "from-zip.img")
	if err := BuildESP(BuildOptions{
		OpenCoreZip:        ocZip,
		BinaryDataZip:      resZip,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		GraphicalPicker:    true,
		SIPEnabled:         true,
		ImageSizeMiB:       48,
	}, dst); err != nil {
		t.Fatalf("BuildESP from zips: %v", err)
	}

	// Verify chime + GoldenGate included and Syrah excluded, and test InspectVirtualSMC on a standalone FAT32 slice too.
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	esp, err := diskfs.FindGPTPartitionByType(diskfs.NewFileReader(f), diskfs.ESPTypeGUID)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	partOff, partSize, err := esp.ByteRange()
	if err != nil {
		t.Fatal(err)
	}
	fatOnlyPath := filepath.Join(tmp, "fat32-only.img")
	if err := os.WriteFile(fatOnlyPath, raw[partOff:partOff+partSize], 0o644); err != nil {
		t.Fatal(err)
	}
	status, err := InspectVirtualSMC(fatOnlyPath)
	if err != nil {
		t.Fatalf("InspectVirtualSMC(fat32-only): %v", err)
	}
	if status.Classification != EFIClassStandard || !status.Ready {
		t.Fatalf("fat32-only status = %+v, want standard+ready", status)
	}

	// Also verify qcow2 image inspection works cleanly.
	qcowPath := filepath.Join(tmp, "oc.qcow2")
	if err := os.WriteFile(qcowPath, wrapRawAsQcow2(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	qStatus, err := InspectVirtualSMC(qcowPath)
	if err != nil {
		t.Fatalf("InspectVirtualSMC(qcow2): %v", err)
	}
	if qStatus.Classification != EFIClassStandard || !qStatus.Ready {
		t.Fatalf("qcow2 status = %+v, want standard+ready", qStatus)
	}
}

func TestInspectVirtualSMCDetectsMissingWrongOrderDisabledAndCustomEFI(t *testing.T) {
	ocDir := writeMockOpenCoreDir(t)
	kextRoot := t.TempDir()
	liluDir := writeMockKextBundle(t, kextRoot, "Lilu.kext", "as.vit9696.Lilu", "Lilu", nil)
	vsmcDir := writeMockKextBundle(t, kextRoot, "VirtualSMC.kext", "as.vit9696.VirtualSMC", "VirtualSMC", []string{"as.vit9696.Lilu"})
	gfxDir := writeMockKextBundle(t, kextRoot, "ReimsGraphics.kext", "ai.aneesiqbal.ReimsGraphics", "ReimsGraphics", nil)
	customKextDir := writeMockKextBundle(t, kextRoot, "WhateverGreen.kext", "as.vit9696.WhateverGreen", "WhateverGreen", nil)

	// 1. Standard image missing Lilu + VirtualSMC -> CanAutoUpgrade = true.
	legacyImg := filepath.Join(t.TempDir(), "legacy.img")
	keySupport := false
	pollHotKeys := true
	legacySMBIOS, _ := GenerateSMBIOS("iMacPro1,1")
	legacySMBIOS.ROM = "AA:BB:CC:DD:EE:FF"
	if err := BuildESP(BuildOptions{
		OpenCoreDir:   ocDir,
		ExtraKexts:    []KextSpec{{Path: gfxDir}},
		SMBIOS:        legacySMBIOS,
		GuestLang:     "ja-JP:0",
		SIPEnabled:    true,
		ShowPicker:    true,
		PickerTimeout: 9,
		BootArgs:      "keepsyms=1 debug=0x100",
		HideVM:        true,
		PrebootInput: PrebootInputConfig{
			KeySupport:       &keySupport,
			PollAppleHotKeys: &pollHotKeys,
			Drivers:          []PrebootDriver{{Path: "OpenUsbKbDxe.efi", LoadEarly: true, Data: []byte("usb-kbd")}},
		},
		ImageSizeMiB: 48,
	}, legacyImg); err != nil {
		t.Fatalf("build legacy image: %v", err)
	}
	st, err := InspectVirtualSMC(legacyImg)
	if err != nil {
		t.Fatalf("InspectVirtualSMC(legacy): %v", err)
	}
	if st.Classification != EFIClassStandard || st.Ready || !st.CanAutoUpgrade {
		t.Fatalf("legacy status = %+v, want standard, !ready, CanAutoUpgrade=true", st)
	}

	// Upgrade the legacy standard image and verify preservation!
	upgradedImg := filepath.Join(t.TempDir(), "upgraded.img")
	var asm ESPAssembler
	if err := asm.Upgrade(legacyImg, UpgradeOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ExtraKexts:         []KextSpec{{Path: gfxDir}},
		ImageSizeMiB:       48,
	}, upgradedImg); err != nil {
		t.Fatalf("UpgradeVirtualSMC: %v", err)
	}
	upSt, err := asm.Inspect(upgradedImg)
	if err != nil {
		t.Fatalf("InspectVirtualSMC(upgraded): %v", err)
	}
	if upSt.Classification != EFIClassStandard || !upSt.Ready || upSt.CanAutoUpgrade {
		t.Fatalf("upgraded status = %+v, want standard+ready", upSt)
	}
	upCfg, err := ReadConfigPlist(upgradedImg)
	if err != nil {
		t.Fatal(err)
	}
	if gotID, ok := ReadSMBIOS(upCfg); !ok || gotID != legacySMBIOS {
		t.Fatalf("upgrade did not preserve SMBIOS: got=%+v want=%+v", gotID, legacySMBIOS)
	}
	if gotLang, ok := ReadPrevLang(upCfg); !ok || gotLang != "ja-JP:0" {
		t.Fatalf("upgrade did not preserve GuestLang: got=(%q,%v)", gotLang, ok)
	}
	upRoot, err := parsePlistDoc(upCfg)
	if err != nil {
		t.Fatal(err)
	}
	if ks, _ := upRoot.lookupPath("UEFI", "Input", "KeySupport").asBool(); ks != false {
		t.Fatal("upgrade did not preserve PrebootInput KeySupport=false")
	}
	if args, _ := upRoot.lookupPath("NVRAM", "Add", AppleNVRAMGUID, "boot-args").asString(); args != "keepsyms=1 debug=0x100" {
		t.Fatalf("upgrade did not preserve boot-args: %q", args)
	}

	// 2. Wrong order (VirtualSMC before Lilu) -> !Ready, !OrderValid.
	wrongOrderImg := filepath.Join(t.TempDir(), "wrong-order.img")
	buildMutatedTestESP(t, ocDir, liluDir, vsmcDir, wrongOrderImg, func(root *plistNode, files map[string][]byte) {
		kAdd := root.lookupPath("Kernel", "Add")
		kAdd.arr[0], kAdd.arr[1] = kAdd.arr[1], kAdd.arr[0]
	})
	woSt, err := InspectVirtualSMC(wrongOrderImg)
	if err != nil {
		t.Fatal(err)
	}
	if woSt.Ready || woSt.OrderValid || woSt.Classification != EFIClassStandard {
		t.Fatalf("wrong-order status = %+v", woSt)
	}

	// 3. Disabled VirtualSMC in Kernel > Add -> !Ready, !VirtualSMCEnabled.
	disabledImg := filepath.Join(t.TempDir(), "disabled.img")
	buildMutatedTestESP(t, ocDir, liluDir, vsmcDir, disabledImg, func(root *plistNode, files map[string][]byte) {
		kAdd := root.lookupPath("Kernel", "Add")
		kAdd.arr[1].set("Enabled", newBoolNode(false))
	})
	disSt, err := InspectVirtualSMC(disabledImg)
	if err != nil {
		t.Fatal(err)
	}
	if disSt.Ready || disSt.VirtualSMCEnabled || !disSt.VirtualSMCConfigured {
		t.Fatalf("disabled status = %+v", disSt)
	}

	// 4. Configured in plist, but missing VirtualSMC binary on disk -> !Ready, !VirtualSMCFilePresent.
	missingFileImg := filepath.Join(t.TempDir(), "missing-bin.img")
	buildMutatedTestESP(t, ocDir, liluDir, vsmcDir, missingFileImg, func(root *plistNode, files map[string][]byte) {
		delete(files, "EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC")
	})
	mfSt, err := InspectVirtualSMC(missingFileImg)
	if err != nil {
		t.Fatal(err)
	}
	if mfSt.Ready || mfSt.VirtualSMCFilePresent || !mfSt.LiluFilePresent {
		t.Fatalf("missing-bin status = %+v", mfSt)
	}

	// 5. Custom EFI (unrecognized kext WhateverGreen.kext) -> EFIClassCustom, fail-closed!
	customImg := filepath.Join(t.TempDir(), "custom.img")
	if err := BuildESP(BuildOptions{
		OpenCoreDir:  ocDir,
		ExtraKexts:   []KextSpec{{Path: customKextDir}},
		ImageSizeMiB: 48,
	}, customImg); err != nil {
		t.Fatalf("build custom image: %v", err)
	}
	custSt, err := InspectVirtualSMC(customImg)
	if err != nil {
		t.Fatal(err)
	}
	if custSt.Classification != EFIClassCustom || custSt.CanAutoUpgrade || len(custSt.CustomReasons) == 0 {
		t.Fatalf("custom status = %+v, want EFIClassCustom with CanAutoUpgrade=false", custSt)
	}
	if err := UpgradeVirtualSMC(customImg, UpgradeOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
	}, filepath.Join(t.TempDir(), "should-not-exist.img")); err == nil || !strings.Contains(err.Error(), "custom") {
		t.Fatalf("expected fail-closed custom EFI refusal, got %v", err)
	}

	// 6. Custom EFI via custom ACPI SSDT -> EFIClassCustom.
	customACPIImg := filepath.Join(t.TempDir(), "custom-acpi.img")
	if err := BuildESP(BuildOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ACPITables:         []ACPITable{{Name: "SSDT-CUSTOM.aml", Data: []byte("AML")}},
		ImageSizeMiB:       48,
	}, customACPIImg); err != nil {
		t.Fatal(err)
	}
	acpiSt, err := InspectVirtualSMC(customACPIImg)
	if err != nil {
		t.Fatal(err)
	}
	if acpiSt.Classification != EFIClassCustom {
		t.Fatalf("custom ACPI status = %+v, want EFIClassCustom", acpiSt)
	}

	// reims-util writes 0 in every new image. It is ours, not a user edit.
	oldTrim := filepath.Join(t.TempDir(), "old-trim.img")
	buildMutatedTestESP(t, ocDir, liluDir, vsmcDir, oldTrim, func(root *plistNode, _ map[string][]byte) {
		root.ensureDict("Kernel", "Quirks").set("SetApfsTrimTimeout", newIntNode(0))
	})
	if got, err := InspectVirtualSMC(oldTrim); err != nil || got.Classification != EFIClassStandard {
		t.Fatalf("reims-util trim setting: %+v %v", got, err)
	}

	// 7. User-edited quirks, security, boot, APFS, output, ConnectDrivers, NVRAM,
	// or disabled standard ACPI/UEFI entries must be classified as EFIClassCustom
	// so UpgradeVirtualSMC never silently overwrites user choices.
	customCases := []struct {
		name   string
		mutate func(root *plistNode, files map[string][]byte)
	}{
		{"Kernel Quirks", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("Kernel", "Quirks").set("ProvideCurrentCpuInfo", newBoolNode(false))
		}},
		{"User APFS trim timeout", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("Kernel", "Quirks").set("SetApfsTrimTimeout", newIntNode(5000))
		}},
		{"Booter Quirks", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("Booter", "Quirks").set("SetupVirtualMap", newBoolNode(true))
		}},
		{"Misc Security", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("Misc", "Security").set("SecureBootModel", newStringNode("Default"))
		}},
		{"Misc Boot HideAuxiliary", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("Misc", "Boot").set("HideAuxiliary", newBoolNode(true))
		}},
		{"UEFI Output Resolution", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("UEFI", "Output").set("Resolution", newStringNode("1920x1080"))
		}},
		{"UEFI APFS MinVersion", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("UEFI", "APFS").set("MinVersion", newIntNode(0))
		}},
		{"UEFI ConnectDrivers", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("UEFI").set("ConnectDrivers", newBoolNode(false))
		}},
		{"Disabled standard ACPI entry", func(root *plistNode, _ map[string][]byte) {
			if arr := root.lookupPath("ACPI", "Add"); arr != nil && len(arr.arr) > 0 {
				arr.arr[0].set("Enabled", newBoolNode(false))
			}
		}},
		{"Disabled standard UEFI driver", func(root *plistNode, _ map[string][]byte) {
			if arr := root.lookupPath("UEFI", "Drivers"); arr != nil && len(arr.arr) > 0 {
				arr.arr[0].set("Enabled", newBoolNode(false))
			}
		}},
		{"Custom NVRAM variable", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("NVRAM", "Add", AppleNVRAMGUID).set("custom-var", newStringNode("1"))
		}},
		{"Custom NVRAM GUID", func(root *plistNode, _ map[string][]byte) {
			root.ensureDict("NVRAM", "Add", "11111111-2222-3333-4444-555555555555").set("foo", newStringNode("bar"))
		}},
	}
	for _, tc := range customCases {
		t.Run(tc.name, func(t *testing.T) {
			imgPath := filepath.Join(t.TempDir(), "custom-edit.img")
			buildMutatedTestESP(t, ocDir, liluDir, vsmcDir, imgPath, tc.mutate)
			got, err := InspectVirtualSMC(imgPath)
			if err != nil {
				t.Fatal(err)
			}
			if got.Classification != EFIClassCustom || got.CanAutoUpgrade || len(got.CustomReasons) == 0 {
				t.Fatalf("%s: status = %+v, want EFIClassCustom", tc.name, got)
			}
		})
	}
}

func buildMutatedTestESP(t *testing.T, ocDir, liluDir, vsmcDir, dst string, mutate func(root *plistNode, files map[string][]byte)) {
	t.Helper()
	baseImg := filepath.Join(t.TempDir(), "base.img")
	if err := BuildESP(BuildOptions{
		OpenCoreDir:        ocDir,
		LiluKextPath:       liluDir,
		VirtualSMCKextPath: vsmcDir,
		ImageSizeMiB:       48,
	}, baseImg); err != nil {
		t.Fatalf("build base ESP: %v", err)
	}
	f, err := os.Open(baseImg)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := diskfs.NewFileReader(f)
	esp, err := diskfs.FindGPTPartitionByType(r, diskfs.ESPTypeGUID)
	if err != nil {
		t.Fatal(err)
	}
	pr, err := diskfs.PartitionReader(r, esp)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := diskfs.OpenFAT32(pr, 0)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	if err := fs.Walk(func(p string, ent diskfs.DirEntry) error {
		if ent.Attr&0x10 != 0 {
			return nil
		}
		b, rerr := fs.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		files[p] = b
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	root, err := parsePlistDoc(files["EFI/OC/config.plist"])
	if err != nil {
		t.Fatal(err)
	}
	mutate(root, files)
	cfgBytes, err := marshalPlistDoc(root)
	if err != nil {
		t.Fatal(err)
	}
	files["EFI/OC/config.plist"] = cfgBytes
	if err := diskfs.BuildESPImage(dst, 48, files); err != nil {
		t.Fatalf("rebuild mutated ESP: %v", err)
	}
}
