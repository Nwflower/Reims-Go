package opencore

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

// EFIClassification classifies an existing OpenCore image for fail-closed
// VirtualSMC migration decisions.
type EFIClassification string

const (
	// EFIClassStandard identifies a standard Reims-managed OpenCore EFI image
	// containing only known standard drivers, ACPI tables, patches, and kexts.
	EFIClassStandard EFIClassification = "standard"
	// EFIClassCustom identifies a user-customized or unrecognized OpenCore EFI
	// image that must never be silently overwritten by automated migration.
	EFIClassCustom EFIClassification = "custom"
	// EFIClassInvalid identifies an unreadable or malformed image lacking
	// required OpenCore structure or config.plist.
	EFIClassInvalid EFIClassification = "invalid"
)

// VirtualSMCStatus reports the offline inspection result of an OpenCore GPT
// disk image (raw or qcow2) or standalone FAT32 ESP volume image.
type VirtualSMCStatus struct {
	Classification        EFIClassification
	Ready                 bool
	CanAutoUpgrade        bool
	LiluFilePresent       bool
	VirtualSMCFilePresent bool
	LiluConfigured        bool
	LiluEnabled           bool
	LiluIndex             int
	VirtualSMCConfigured  bool
	VirtualSMCEnabled     bool
	VirtualSMCIndex       int
	OrderValid            bool
	CustomReasons         []string
	Issues                []string
}

// UpgradeOptions supplies the pinned OpenCore and kext inputs used to rebuild
// a standard OpenCore image with Lilu + VirtualSMC while preserving identity
// and boot settings from the source image.
type UpgradeOptions struct {
	OpenCoreDir        string
	OpenCoreZip        string
	ResourcesDir       string
	BinaryDataZip      string
	SamplePlistPath    string
	SamplePlist        []byte
	LiluKextPath       string
	VirtualSMCKextPath string
	ExtraKexts         []KextSpec
	ImageSizeMiB       int
}

// ESPAssembler provides a structured facade over native OpenCore ESP assembly,
// offline VirtualSMC inspection, and fail-closed standard EFI upgrades.
type ESPAssembler struct{}

// Build assembles a pure-Go OpenCore ESP raw disk image at dstRawPath.
func (ESPAssembler) Build(opts BuildOptions, dstRawPath string) error {
	return BuildESP(opts, dstRawPath)
}

// Inspect performs offline VirtualSMC and standard-vs-custom classification on
// a raw GPT, qcow2 GPT, or raw FAT32 ESP image.
func (ESPAssembler) Inspect(imagePath string) (VirtualSMCStatus, error) {
	return InspectVirtualSMC(imagePath)
}

// Upgrade migrates a standard OpenCore image to load Lilu + VirtualSMC while
// preserving SMBIOS, language, SIP, picker, boot-args, and preboot input.
func (ESPAssembler) Upgrade(srcImagePath string, opts UpgradeOptions, dstRawPath string) error {
	return UpgradeVirtualSMC(srcImagePath, opts, dstRawPath)
}

var standardKnownKexts = map[string]bool{
	"lilu.kext":                                   true,
	"virtualsmc.kext":                             true,
	"graft.kext":                                  true,
	"reimsgraphics.kext":                          true,
	"rgfxgate.kext":                               true,
	"reimswifi.kext":                              true,
	"reimswifiawdl.kext":                          true,
	"reimsgraphicsloader.kext":                    true,
	"rgfxiographicsfamilybridge.kext":             true,
	"rgfxapplegraphicsdevicecontrolbridge.kext":   true,
	"reimsvgpu.kext":                              true,
	"appleparavirtgpuloader.kext":                 true,
	"iogpufamilybridge.kext":                      true,
	"iographicsfamilybridge.kext":                 true,
	"applegraphicsdevicecontrolbridge.kext":       true,
	"appleparavirtiosurface.kext":                 true,
	"appleparavirtgpuiogpufamily.kext":            true,
	"apvdisplayport.kext":                         true,
}

var standardKnownDrivers = map[string]bool{
	"openruntime.efi":      true,
	"openhfsplus.efi":      true,
	"hfsplus.efi":          true,
	"opencanopy.efi":       true,
	"audiodxe.efi":         true,
	"openpartitiondxe.efi": true,
	"resetnvramentry.efi":  true,
	"reimstablet.efi":      true,
	"openusbkbdxe.efi":     true,
}

var standardKnownACPI = map[string]bool{
	"ssdt-ec-usbx.aml": true,
}

func openESPOrRawFAT32(imagePath string) (*diskfs.FAT32, func() error, error) {
	d, _, err := openDisk(imagePath, false)
	if err != nil {
		return nil, nil, err
	}
	if esp, gptErr := diskfs.FindGPTPartitionByType(d, diskfs.ESPTypeGUID); gptErr == nil {
		partReader, err := diskfs.PartitionReader(d, esp)
		if err != nil {
			_ = d.Close()
			return nil, nil, err
		}
		fs, err := diskfs.OpenFAT32(partReader, 0)
		if err != nil {
			_ = d.Close()
			return nil, nil, err
		}
		return fs, d.Close, nil
	}
	// Fallback: standalone FAT32 partition image without a GPT wrapper.
	fs, err := diskfs.OpenFAT32(d, 0)
	if err != nil {
		_ = d.Close()
		return nil, nil, fmt.Errorf("image is neither GPT ESP nor FAT32 volume: %w", err)
	}
	return fs, d.Close, nil
}

// InspectVirtualSMC inspects an OpenCore image offline (raw GPT, qcow2 GPT, or
// raw FAT32 volume) to verify Lilu + VirtualSMC on-disk presence, Kernel > Add
// enablement and load order, and fail-closed standard vs custom classification.
func InspectVirtualSMC(imagePath string) (VirtualSMCStatus, error) {
	st := VirtualSMCStatus{
		Classification:  EFIClassInvalid,
		LiluIndex:       -1,
		VirtualSMCIndex: -1,
	}
	fs, closeFn, err := openESPOrRawFAT32(imagePath)
	if err != nil {
		st.Issues = append(st.Issues, err.Error())
		return st, err
	}
	defer closeFn()

	if ent, _ := fs.FindPath("EFI/BOOT/BOOTx64.efi"); ent == nil {
		st.Issues = append(st.Issues, "missing EFI/BOOT/BOOTx64.efi")
	}
	if ent, _ := fs.FindPath("EFI/OC/OpenCore.efi"); ent == nil {
		st.Issues = append(st.Issues, "missing EFI/OC/OpenCore.efi")
	}
	cfgBytes, err := fs.ReadFile("EFI/OC/config.plist")
	if err != nil {
		st.Issues = append(st.Issues, "missing EFI/OC/config.plist")
		return st, nil
	}
	root, err := parsePlistDoc(cfgBytes)
	if err != nil || root.kind != plistDict {
		st.Issues = append(st.Issues, "invalid EFI/OC/config.plist XML")
		return st, nil
	}

	inspectKextEntries(fs, root, &st)
	st.CustomReasons = classifyCustomReasons(fs, root)
	if len(st.Issues) > 0 && hasMissingCoreBootFiles(st.Issues) {
		st.Classification = EFIClassInvalid
	} else if len(st.CustomReasons) > 0 {
		st.Classification = EFIClassCustom
	} else {
		st.Classification = EFIClassStandard
	}

	st.OrderValid = st.LiluEnabled && st.VirtualSMCEnabled && st.LiluIndex >= 0 && st.VirtualSMCIndex > st.LiluIndex
	if !st.LiluFilePresent {
		st.Issues = append(st.Issues, "EFI/OC/Kexts/Lilu.kext files missing on disk")
	}
	if !st.VirtualSMCFilePresent {
		st.Issues = append(st.Issues, "EFI/OC/Kexts/VirtualSMC.kext files missing on disk")
	}
	if !st.LiluConfigured {
		st.Issues = append(st.Issues, "Lilu.kext missing from Kernel > Add")
	} else if !st.LiluEnabled {
		st.Issues = append(st.Issues, "Lilu.kext is disabled in Kernel > Add")
	}
	if !st.VirtualSMCConfigured {
		st.Issues = append(st.Issues, "VirtualSMC.kext missing from Kernel > Add")
	} else if !st.VirtualSMCEnabled {
		st.Issues = append(st.Issues, "VirtualSMC.kext is disabled in Kernel > Add")
	}
	if st.LiluEnabled && st.VirtualSMCEnabled && !st.OrderValid {
		st.Issues = append(st.Issues, fmt.Sprintf("invalid kext load order: Lilu.kext (%d) must precede VirtualSMC.kext (%d)", st.LiluIndex, st.VirtualSMCIndex))
	}

	st.Ready = st.LiluFilePresent && st.VirtualSMCFilePresent && st.OrderValid && !hasMissingCoreBootFiles(st.Issues)
	st.CanAutoUpgrade = st.Classification == EFIClassStandard && !st.Ready
	return st, nil
}

func hasMissingCoreBootFiles(issues []string) bool {
	for _, s := range issues {
		if strings.HasPrefix(s, "missing EFI/BOOT/") || strings.HasPrefix(s, "missing EFI/OC/OpenCore.efi") {
			return true
		}
	}
	return false
}

func inspectKextEntries(fs *diskfs.FAT32, root *plistNode, st *VirtualSMCStatus) {
	liluExe := "Contents/MacOS/Lilu"
	vsmcExe := "Contents/MacOS/VirtualSMC"
	liluPlist := "Contents/Info.plist"
	vsmcPlist := "Contents/Info.plist"

	if kAdd := root.lookupPath("Kernel", "Add"); kAdd != nil && kAdd.kind == plistArray {
		for idx, item := range kAdd.arr {
			if item == nil || item.kind != plistDict {
				continue
			}
			bundle, _ := item.get("BundlePath").asString()
			enabled, _ := item.get("Enabled").asBool()
			exePath, _ := item.get("ExecutablePath").asString()
			plistPath, _ := item.get("PlistPath").asString()

			switch strings.ToLower(strings.TrimSpace(bundle)) {
			case "lilu.kext":
				st.LiluConfigured = true
				if enabled && !st.LiluEnabled {
					st.LiluEnabled = true
					st.LiluIndex = idx
					if exePath != "" {
						liluExe = exePath
					}
					if plistPath != "" {
						liluPlist = plistPath
					}
				}
			case "virtualsmc.kext":
				st.VirtualSMCConfigured = true
				if enabled && !st.VirtualSMCEnabled {
					st.VirtualSMCEnabled = true
					st.VirtualSMCIndex = idx
					if exePath != "" {
						vsmcExe = exePath
					}
					if plistPath != "" {
						vsmcPlist = plistPath
					}
				}
			}
		}
	}

	st.LiluFilePresent = kextFilesExist(fs, "Lilu.kext", liluPlist, liluExe)
	st.VirtualSMCFilePresent = kextFilesExist(fs, "VirtualSMC.kext", vsmcPlist, vsmcExe)
}

func kextFilesExist(fs *diskfs.FAT32, bundle, plistRel, exeRel string) bool {
	if ent, _ := fs.FindPath("EFI/OC/Kexts/" + bundle + "/" + strings.TrimLeft(plistRel, "/")); ent == nil || ent.Attr&0x10 != 0 {
		return false
	}
	if strings.TrimSpace(exeRel) != "" {
		if ent, _ := fs.FindPath("EFI/OC/Kexts/" + bundle + "/" + strings.TrimLeft(exeRel, "/")); ent == nil || ent.Attr&0x10 != 0 {
			return false
		}
	}
	return true
}

func classifyCustomReasons(fs *diskfs.FAT32, root *plistNode) []string {
	var reasons []string
	add := func(msg string) { reasons = append(reasons, msg) }

	// PlatformInfo > Generic must hold a recognizable SMBIOS identity.
	gen := root.lookupPath("PlatformInfo", "Generic")
	if gen == nil || gen.kind != plistDict {
		add("missing PlatformInfo > Generic")
	} else {
		for _, k := range []string{"SystemProductName", "SystemSerialNumber", "MLB", "SystemUUID"} {
			if s, ok := gen.get(k).asString(); !ok || strings.TrimSpace(s) == "" {
				add("PlatformInfo > Generic missing " + k)
			}
		}
		if rom, ok := gen.get("ROM").asData(); !ok || len(rom) != 6 {
			add("PlatformInfo > Generic missing 6-byte ROM")
		}
	}

	// ACPI checks.
	if arr := root.lookupPath("ACPI", "Add"); arr != nil && arr.kind == plistArray {
		for _, item := range arr.arr {
			if p, _ := item.get("Path").asString(); p != "" && !standardKnownACPI[strings.ToLower(p)] {
				add("custom ACPI table " + p)
			}
		}
	}
	for _, section := range [][2]string{
		{"ACPI", "Delete"},
		{"ACPI", "Patch"},
		{"Booter", "MmioWhitelist"},
		{"Booter", "Patch"},
		{"Kernel", "Block"},
		{"Kernel", "Force"},
		{"Misc", "Entries"},
		{"Misc", "Tools"},
	} {
		if hasEnabledOrPresentItems(root.lookupPath(section[0], section[1])) {
			add("custom " + section[0] + " > " + section[1] + " entries")
		}
	}

	// DeviceProperties > Add must be empty for standard images.
	if dpAdd := root.lookupPath("DeviceProperties", "Add"); dpAdd != nil && dpAdd.kind == plistDict && len(dpAdd.dict) > 0 {
		add("custom DeviceProperties > Add entries")
	}

	// Kernel > Add kexts must all be in the standard allowlist.
	if kAdd := root.lookupPath("Kernel", "Add"); kAdd != nil && kAdd.kind == plistArray {
		for _, item := range kAdd.arr {
			if b, _ := item.get("BundlePath").asString(); b != "" && !standardKnownKexts[strings.ToLower(b)] {
				add("unrecognized kext " + b)
			}
		}
	}

	// Kernel > Patch may only contain the standard hide-VM patches.
	if kPatch := root.lookupPath("Kernel", "Patch"); kPatch != nil && kPatch.kind == plistArray {
		for _, item := range kPatch.arr {
			if en, _ := item.get("Enabled").asBool(); !en {
				continue
			}
			if !isStandardHideVMPatch(item) {
				add("custom Kernel > Patch entry")
				break
			}
		}
	}

	// UEFI > Drivers must all be in the standard allowlist.
	if drvs := root.lookupPath("UEFI", "Drivers"); drvs != nil && drvs.kind == plistArray {
		for _, item := range drvs.arr {
			if p, _ := item.get("Path").asString(); p != "" && !standardKnownDrivers[strings.ToLower(p)] {
				add("unrecognized UEFI driver " + p)
			}
		}
	}

	// On-disk EFI/OC/Kexts directory must not contain unrecognized .kext bundles.
	if kextDir, _ := fs.FindPath("EFI/OC/Kexts"); kextDir != nil && kextDir.Attr&0x10 != 0 && kextDir.FirstCluster >= 2 {
		if entries, err := fs.ReadDir(kextDir.FirstCluster); err == nil {
			for _, ent := range entries {
				if ent.Name == "." || ent.Name == ".." {
					continue
				}
				if strings.HasSuffix(strings.ToLower(ent.Name), ".kext") && !standardKnownKexts[strings.ToLower(ent.Name)] {
					add("unrecognized on-disk kext " + ent.Name)
				}
			}
		}
	}

	return reasons
}

func hasEnabledOrPresentItems(arr *plistNode) bool {
	if arr == nil || arr.kind != plistArray || len(arr.arr) == 0 {
		return false
	}
	for _, item := range arr.arr {
		if item == nil {
			continue
		}
		if item.kind != plistDict {
			return true
		}
		if en, ok := item.get("Enabled").asBool(); !ok || en {
			return true
		}
	}
	return false
}

func isStandardHideVMPatch(p *plistNode) bool {
	if p == nil || p.kind != plistDict {
		return false
	}
	id, _ := p.get("Identifier").asString()
	if id != "kernel" {
		return false
	}
	find, _ := p.get("Find").asData()
	repl, _ := p.get("Replace").asData()
	for _, spec := range hideVMKernelPatches {
		if bytes.Equal(find, spec.find) && bytes.Equal(repl, spec.replace) {
			return true
		}
	}
	return false
}

// UpgradeVirtualSMC rebuilds a standard OpenCore image at dstRawPath with Lilu
// + VirtualSMC enabled while preserving the source image's SMBIOS (including
// ROM), language, SIP, picker, boot-args, and FileVault preboot input settings.
// Unrecognized custom or invalid EFI images are rejected fail-closed.
func UpgradeVirtualSMC(srcImagePath string, opts UpgradeOptions, dstRawPath string) error {
	status, err := InspectVirtualSMC(srcImagePath)
	if err != nil {
		return fmt.Errorf("inspect source OpenCore image: %w", err)
	}
	if status.Classification != EFIClassStandard {
		return fmt.Errorf("refusing automatic VirtualSMC upgrade for %s EFI image: %s",
			status.Classification, strings.Join(status.CustomReasons, "; "))
	}

	fs, closeFn, err := openESPOrRawFAT32(srcImagePath)
	if err != nil {
		return err
	}
	defer closeFn()

	cfgBytes, err := fs.ReadFile("EFI/OC/config.plist")
	if err != nil {
		return err
	}
	root, err := parsePlistDoc(cfgBytes)
	if err != nil {
		return err
	}

	stageParent := filepath.Dir(dstRawPath)
	if err := os.MkdirAll(stageParent, 0o755); err != nil {
		return fmt.Errorf("prepare preserved kext stage parent: %w", err)
	}
	stageDir, err := os.MkdirTemp(stageParent, ".reims-oc-preserve-*")
	if err != nil {
		return fmt.Errorf("create preserved kext stage dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	buildOpts, err := extractPreservedBuildOptions(fs, root, opts, stageDir)
	if err != nil {
		return err
	}
	return BuildESP(buildOpts, dstRawPath)
}

func extractPreservedKexts(fs *diskfs.FAT32, root *plistNode, stageDir string) ([]KextSpec, error) {
	kAdd := root.lookupPath("Kernel", "Add")
	if kAdd == nil || kAdd.kind != plistArray {
		return nil, nil
	}
	var specs []KextSpec
	for _, item := range kAdd.arr {
		if item == nil || item.kind != plistDict {
			continue
		}
		if en, ok := item.get("Enabled").asBool(); ok && !en {
			continue
		}
		bundle, _ := item.get("BundlePath").asString()
		bundle = strings.Trim(strings.ReplaceAll(strings.TrimSpace(bundle), "\\", "/"), "/")
		if bundle == "" || strings.EqualFold(bundle, "Lilu.kext") || strings.EqualFold(bundle, "VirtualSMC.kext") {
			continue
		}
		if strings.Contains(bundle, "/") || strings.Contains(bundle, "..") {
			return nil, fmt.Errorf("unsupported nested preserved kext path %q", bundle)
		}
		prefix := "EFI/OC/Kexts/" + bundle + "/"
		prefixLower := strings.ToLower(prefix)
		bundleDir := filepath.Join(stageDir, bundle)
		var copied int
		if err := fs.Walk(func(p string, ent diskfs.DirEntry) error {
			if ent.Attr&0x10 != 0 {
				return nil
			}
			norm := strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/")
			if !strings.HasPrefix(strings.ToLower(norm), prefixLower) {
				return nil
			}
			rel := norm[len(prefix):]
			if rel == "" || strings.Contains(rel, "..") {
				return nil
			}
			data, rerr := fs.ReadFile(norm)
			if rerr != nil {
				return fmt.Errorf("read preserved kext file %s: %w", norm, rerr)
			}
			dst := filepath.Join(bundleDir, filepath.FromSlash(rel))
			if merr := os.MkdirAll(filepath.Dir(dst), 0o755); merr != nil {
				return merr
			}
			if werr := os.WriteFile(dst, data, 0o644); werr != nil {
				return werr
			}
			copied++
			return nil
		}); err != nil {
			return nil, err
		}
		if copied == 0 {
			return nil, fmt.Errorf("preserved kext %s files missing from source image", bundle)
		}
		minK, _ := item.get("MinKernel").asString()
		maxK, _ := item.get("MaxKernel").asString()
		specs = append(specs, KextSpec{
			Path:      bundleDir,
			MinKernel: minK,
			MaxKernel: maxK,
		})
	}
	return specs, nil
}

func extractPreservedBuildOptions(fs *diskfs.FAT32, root *plistNode, opts UpgradeOptions, stageDir string) (BuildOptions, error) {
	gen := root.lookupPath("PlatformInfo", "Generic")
	var smbios SMBIOSIdentity
	smbios.Model, _ = gen.get("SystemProductName").asString()
	smbios.Serial, _ = gen.get("SystemSerialNumber").asString()
	smbios.MLB, _ = gen.get("MLB").asString()
	smbios.UUID, _ = gen.get("SystemUUID").asString()
	if rom, ok := gen.get("ROM").asData(); ok && len(rom) == 6 {
		smbios.ROM = fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X",
			rom[0], rom[1], rom[2], rom[3], rom[4], rom[5])
	}

	nvAdd := root.lookupPath("NVRAM", "Add", AppleNVRAMGUID)
	bootArgs, _ := nvAdd.get("boot-args").asString()
	guestLang := ""
	if langRaw, ok := nvAdd.get("prev-lang:kbd").asData(); ok {
		guestLang = strings.TrimSpace(strings.TrimRight(string(langRaw), "\x00"))
	}
	var csrBytes []byte
	sipEnabled := true
	if csr, ok := nvAdd.get("csr-active-config").asData(); ok && len(csr) == 4 {
		csrBytes = append([]byte(nil), csr...)
		sipEnabled = binary.LittleEndian.Uint32(csr) == 0
	}

	boot := root.lookupPath("Misc", "Boot")
	showPicker, _ := boot.get("ShowPicker").asBool()
	timeout := 5
	if tv, ok := boot.get("Timeout").asInt(); ok {
		timeout = int(tv)
	}
	pickerMode, _ := boot.get("PickerMode").asString()
	graphical := strings.EqualFold(pickerMode, "External")

	var preboot PrebootInputConfig
	if poll, ok := boot.get("PollAppleHotKeys").asBool(); ok {
		preboot.PollAppleHotKeys = &poll
	}
	if inp := root.lookupPath("UEFI", "Input"); inp != nil && inp.kind == plistDict {
		if ks, ok := inp.get("KeySupport").asBool(); ok {
			preboot.KeySupport = &ks
		}
		if mode, ok := inp.get("KeySupportMode").asString(); ok {
			preboot.KeySupportMode = mode
		}
		if ps, ok := inp.get("PointerSupport").asBool(); ok {
			preboot.PointerSupport = &ps
		}
	}
	if drvs := root.lookupPath("UEFI", "Drivers"); drvs != nil && drvs.kind == plistArray {
		for _, item := range drvs.arr {
			p, _ := item.get("Path").asString()
			if !strings.EqualFold(p, "ReimsTablet.efi") && !strings.EqualFold(p, "OpenUsbKbDxe.efi") {
				continue
			}
			en, _ := item.get("Enabled").asBool()
			if !en {
				continue
			}
			drvBytes, rerr := fs.ReadFile("EFI/OC/Drivers/" + p)
			if rerr != nil {
				return BuildOptions{}, fmt.Errorf("read preserved preboot driver %s: %w", p, rerr)
			}
			args, _ := item.get("Arguments").asString()
			comment, _ := item.get("Comment").asString()
			loadEarly, _ := item.get("LoadEarly").asBool()
			preboot.Drivers = append(preboot.Drivers, PrebootDriver{
				Path:      p,
				Arguments: args,
				Comment:   comment,
				LoadEarly: loadEarly,
				Data:      drvBytes,
			})
		}
	}

	hideVM := false
	if kPatch := root.lookupPath("Kernel", "Patch"); kPatch != nil && kPatch.kind == plistArray {
		for _, item := range kPatch.arr {
			if en, _ := item.get("Enabled").asBool(); en && isStandardHideVMPatch(item) {
				hideVM = true
				break
			}
		}
	}
	disableSpoof := true
	if emu := root.lookupPath("Kernel", "Emulate"); emu != nil {
		if d, ok := emu.get("Cpuid1Data").asData(); ok && len(d) > 0 {
			disableSpoof = false
		}
	}

	extraKexts := opts.ExtraKexts
	if len(extraKexts) == 0 {
		preserved, perr := extractPreservedKexts(fs, root, stageDir)
		if perr != nil {
			return BuildOptions{}, perr
		}
		extraKexts = preserved
	}

	return BuildOptions{
		OpenCoreDir:        opts.OpenCoreDir,
		OpenCoreZip:        opts.OpenCoreZip,
		ResourcesDir:       opts.ResourcesDir,
		BinaryDataZip:      opts.BinaryDataZip,
		SamplePlistPath:    opts.SamplePlistPath,
		SamplePlist:        opts.SamplePlist,
		LiluKextPath:       opts.LiluKextPath,
		VirtualSMCKextPath: opts.VirtualSMCKextPath,
		ExtraKexts:         extraKexts,
		SMBIOS:             smbios,
		GuestLang:          guestLang,
		SIPEnabled:         sipEnabled,
		CSRActiveConfig:    csrBytes,
		ShowPicker:         showPicker,
		PickerTimeout:      timeout,
		GraphicalPicker:    graphical,
		BootArgs:           bootArgs,
		DisableCPUIDSpoof:  disableSpoof,
		HideVM:             hideVM,
		PrebootInput:       preboot,
		ImageSizeMiB:       opts.ImageSizeMiB,
	}, nil
}
