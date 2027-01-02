package opencore

import (
	"encoding/binary"
	"fmt"
	"strings"
)

func buildConfigPlist(
	sample []byte,
	opts BuildOptions,
	smbios SMBIOSIdentity,
	romBytes []byte,
	guestLang string,
	driverNames []string,
	acpiTables []ACPITable,
	kexts []loadedKext,
) ([]byte, error) {
	var root *plistNode
	if len(sample) > 0 {
		parsed, err := parsePlistDoc(sample)
		if err != nil {
			return nil, fmt.Errorf("parse Sample.plist: %w", err)
		}
		if parsed.kind != plistDict {
			return nil, fmt.Errorf("Sample.plist root is not a dict")
		}
		root = parsed
	} else {
		root = defaultBaseConfigPlist()
	}

	applyACPIAndBooter(root, acpiTables)
	applyKernelSection(root, opts, kexts)
	applyMiscSection(root, opts)
	applyAppleNVRAM(root, opts, guestLang)
	applyPlatformInfo(root, smbios, romBytes)
	applyUEFISection(root, opts, driverNames)

	return marshalPlistDoc(root)
}

func applyACPIAndBooter(root *plistNode, acpiTables []ACPITable) {
	acpi := root.ensureDict("ACPI")
	acpiAdd := newArrayNode()
	for _, tbl := range acpiTables {
		entry := newDictNode()
		entry.set("Comment", newStringNode(tbl.Comment))
		entry.set("Enabled", newBoolNode(true))
		entry.set("Path", newStringNode(tbl.Name))
		acpiAdd.arr = append(acpiAdd.arr, entry)
	}
	acpi.set("Add", acpiAdd)
	acpi.set("Delete", newArrayNode())
	acpi.set("Patch", newArrayNode())

	booter := root.ensureDict("Booter")
	booter.set("MmioWhitelist", newArrayNode())
	booter.set("Patch", newArrayNode())
	bq := booter.ensureDict("Quirks")
	bq.set("FixupAppleEfiImages", newBoolNode(false))
	bq.set("SetupVirtualMap", newBoolNode(false))

	dp := root.ensureDict("DeviceProperties")
	dp.set("Add", newDictNode())
	dp.set("Delete", newDictNode())
}

func kernelEntries(kexts []loadedKext) *plistNode {
	kAdd := newArrayNode()
	for _, k := range kexts {
		e := newDictNode()
		e.set("Arch", newStringNode("x86_64"))
		e.set("BundlePath", newStringNode(k.bundle))
		e.set("Comment", newStringNode(k.identifier))
		e.set("Enabled", newBoolNode(true))
		exePath := ""
		if k.executable != "" {
			exePath = "Contents/MacOS/" + k.executable
		}
		e.set("ExecutablePath", newStringNode(exePath))
		e.set("MaxKernel", newStringNode(k.maxKernel))
		e.set("MinKernel", newStringNode(k.minKernel))
		e.set("PlistPath", newStringNode("Contents/Info.plist"))
		kAdd.arr = append(kAdd.arr, e)
	}
	return kAdd
}

func applyKernelSection(root *plistNode, opts BuildOptions, kexts []loadedKext) {
	kernel := root.ensureDict("Kernel")
	kAdd := kernelEntries(kexts)
	kernel.set("Add", kAdd)
	kernel.set("Block", newArrayNode())
	kernel.set("Force", newArrayNode())

	emu := kernel.ensureDict("Emulate")
	if !opts.DisableCPUIDSpoof {
		emu.set("Cpuid1Data", newDataNode([]byte{0x54, 0x06, 0x05, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}))
		emu.set("Cpuid1Mask", newDataNode([]byte{0xff, 0xff, 0xff, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}))
	} else {
		emu.set("Cpuid1Data", newDataNode(nil))
		emu.set("Cpuid1Mask", newDataNode(nil))
	}
	emu.set("DummyPowerManagement", newBoolNode(true))

	kPatches := newArrayNode()
	if opts.HideVM {
		kPatches.arr = append(kPatches.arr, buildHideVMKernelPatches()...)
	}
	kernel.set("Patch", kPatches)

	kq := kernel.ensureDict("Quirks")
	kq.set("ForceSecureBootScheme", newBoolNode(true))
	kq.set("ProvideCurrentCpuInfo", newBoolNode(true))
	kq.set("SetApfsTrimTimeout", newIntNode(-1))
}

func applyMiscSection(root *plistNode, opts BuildOptions) {
	misc := root.ensureDict("Misc")
	boot := misc.ensureDict("Boot")
	boot.set("HideAuxiliary", newBoolNode(false))
	pickerMode := "Builtin"
	if opts.GraphicalPicker {
		pickerMode = "External"
	}
	boot.set("PickerMode", newStringNode(pickerMode))
	boot.set("PickerVariant", newStringNode(DefaultPickerVariant))
	pollHotKeys := true
	if opts.PrebootInput.PollAppleHotKeys != nil {
		pollHotKeys = *opts.PrebootInput.PollAppleHotKeys
	}
	boot.set("PollAppleHotKeys", newBoolNode(pollHotKeys))
	boot.set("ShowPicker", newBoolNode(opts.ShowPicker))
	timeout := opts.PickerTimeout
	if timeout < 0 {
		timeout = 5
	}
	boot.set("Timeout", newIntNode(int64(timeout)))
	misc.set("Entries", newArrayNode())
	misc.set("Tools", newArrayNode())

	sec := misc.ensureDict("Security")
	sec.set("AllowSetDefault", newBoolNode(true))
	sec.set("ScanPolicy", newIntNode(0))
	sec.set("SecureBootModel", newStringNode("Disabled"))
	sec.set("Vault", newStringNode("Optional"))
}

func applyPlatformInfo(root *plistNode, smbios SMBIOSIdentity, romBytes []byte) {
	pi := root.ensureDict("PlatformInfo")
	pi.set("Automatic", newBoolNode(true))
	gen := pi.ensureDict("Generic")
	gen.set("SystemProductName", newStringNode(smbios.Model))
	gen.set("SystemSerialNumber", newStringNode(smbios.Serial))
	gen.set("MLB", newStringNode(smbios.MLB))
	gen.set("SystemUUID", newStringNode(smbios.UUID))
	gen.set("ROM", newDataNode(romBytes))
}

func applyUEFISection(root *plistNode, opts BuildOptions, driverNames []string) {
	uefi := root.ensureDict("UEFI")
	apfs := uefi.ensureDict("APFS")
	apfs.set("MinDate", newIntNode(-1))
	apfs.set("MinVersion", newIntNode(-1))
	aud := uefi.ensureDict("Audio")
	aud.set("AudioSupport", newBoolNode(true))
	aud.set("AudioDevice", newStringNode(""))
	aud.set("AudioOutMask", newIntNode(-1))
	aud.set("PlayChime", newStringNode("Auto"))
	uefi.ensureDict("Output").set("Resolution", newStringNode(""))

	inp := uefi.ensureDict("Input")
	if opts.PrebootInput.KeySupport != nil {
		inp.set("KeySupport", newBoolNode(*opts.PrebootInput.KeySupport))
	} else if inp.get("KeySupport") == nil {
		inp.set("KeySupport", newBoolNode(true))
	}
	if strings.TrimSpace(opts.PrebootInput.KeySupportMode) != "" {
		inp.set("KeySupportMode", newStringNode(strings.TrimSpace(opts.PrebootInput.KeySupportMode)))
	}
	if opts.PrebootInput.PointerSupport != nil {
		inp.set("PointerSupport", newBoolNode(*opts.PrebootInput.PointerSupport))
	}

	drvArr := newArrayNode()
	for _, name := range driverNames {
		e := newDictNode()
		e.set("Arguments", newStringNode(""))
		e.set("Comment", newStringNode(""))
		e.set("Enabled", newBoolNode(true))
		e.set("LoadEarly", newBoolNode(false))
		e.set("Path", newStringNode(name))
		drvArr.arr = append(drvArr.arr, e)
	}
	for _, drv := range opts.PrebootInput.Drivers {
		e := newDictNode()
		e.set("Arguments", newStringNode(drv.Arguments))
		e.set("Comment", newStringNode(drv.Comment))
		e.set("Enabled", newBoolNode(true))
		e.set("LoadEarly", newBoolNode(drv.LoadEarly))
		e.set("Path", newStringNode(drv.Path))
		drvArr.arr = append(drvArr.arr, e)
	}
	uefi.set("Drivers", drvArr)
	uefi.set("ReservedMemory", newArrayNode())
}

func applyAppleNVRAM(root *plistNode, opts BuildOptions, guestLang string) {
	nvAdd := root.ensureDict("NVRAM", "Add", AppleNVRAMGUID)
	bootArgs := strings.TrimSpace(opts.BootArgs)
	if bootArgs == "" {
		bootArgs = DefaultBootArgs
	}
	nvAdd.set("boot-args", newStringNode(bootArgs))

	csrBytes := make([]byte, 4)
	if len(opts.CSRActiveConfig) == 4 {
		copy(csrBytes, opts.CSRActiveConfig)
	} else if !opts.SIPEnabled {
		binary.LittleEndian.PutUint32(csrBytes, 0x67)
	}
	nvAdd.set("csr-active-config", newDataNode(csrBytes))
	nvAdd.deleteKey("#INFO (prev-lang:kbd)")
	if guestLang == "" {
		nvAdd.deleteKey("prev-lang:kbd")
	} else {
		nvAdd.set("prev-lang:kbd", newDataNode([]byte(guestLang)))
	}

	nvDel := root.ensureDict("NVRAM", "Delete")
	existing := nvDel.get(AppleNVRAMGUID)
	var delNames []string
	if existing != nil && existing.kind == plistArray {
		for _, item := range existing.arr {
			if s, ok := item.asString(); ok && s != "prev-lang:kbd" {
				delNames = append(delNames, s)
			}
		}
	}
	appendUnique := func(name string) {
		for _, cur := range delNames {
			if cur == name {
				return
			}
		}
		delNames = append(delNames, name)
	}
	appendUnique("boot-args")
	appendUnique("csr-active-config")
	if guestLang != "" {
		appendUnique("prev-lang:kbd")
	}
	delArr := newArrayNode()
	for _, name := range delNames {
		delArr.arr = append(delArr.arr, newStringNode(name))
	}
	nvDel.set(AppleNVRAMGUID, delArr)
}

var hideVMKernelPatches = []struct {
	comment string
	find    []byte
	replace []byte
}{
	{
		comment: "Hide the VM: kern.hibernatecount reads kern.hv_vmm_present (1 of 2)",
		find:    []byte("hibernatehidready\x00hibernatecount\x00"),
		replace: []byte("hibernatehidready\x00hv_vmm_present\x00"),
	},
	{
		comment: "Hide the VM: kern.hv_vmm_present reads kern.hibernatecount (2 of 2)",
		find:    []byte("boot session UUID\x00hv_vmm_present\x00"),
		replace: []byte("boot session UUID\x00hibernatecount\x00"),
	},
}

func buildHideVMKernelPatches() []*plistNode {
	out := make([]*plistNode, 0, len(hideVMKernelPatches))
	for _, spec := range hideVMKernelPatches {
		p := newDictNode()
		p.set("Arch", newStringNode("x86_64"))
		p.set("Base", newStringNode(""))
		p.set("Comment", newStringNode(spec.comment))
		p.set("Count", newIntNode(1))
		p.set("Enabled", newBoolNode(true))
		p.set("Find", newDataNode(spec.find))
		p.set("Identifier", newStringNode("kernel"))
		p.set("Limit", newIntNode(0))
		p.set("Mask", newDataNode(nil))
		p.set("MaxKernel", newStringNode(""))
		p.set("MinKernel", newStringNode(""))
		p.set("Replace", newDataNode(spec.replace))
		p.set("ReplaceMask", newDataNode(nil))
		p.set("Skip", newIntNode(0))
		out = append(out, p)
	}
	return out
}
