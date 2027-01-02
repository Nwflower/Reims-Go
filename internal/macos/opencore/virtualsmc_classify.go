package opencore

import (
	"bytes"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

func classifyCustomReasons(fs *diskfs.FAT32, root *plistNode, wireless *bool) []string {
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
			p, _ := item.get("Path").asString()
			if p != "" && !standardKnownACPI[strings.ToLower(p)] {
				add("custom ACPI table " + p)
				continue
			}
			if en, ok := item.get("Enabled").asBool(); ok && !en && p != "" {
				add("disabled standard ACPI table " + p)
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
		{"UEFI", "ReservedMemory"},
	} {
		if hasEnabledOrPresentItems(root.lookupPath(section[0], section[1])) {
			add("custom " + section[0] + " > " + section[1] + " entries")
		}
	}

	// DeviceProperties > Add and Delete must be empty for standard images.
	if dpAdd := root.lookupPath("DeviceProperties", "Add"); dpAdd != nil && dpAdd.kind == plistDict && len(dpAdd.dict) > 0 {
		add("custom DeviceProperties > Add entries")
	}
	if dpDel := root.lookupPath("DeviceProperties", "Delete"); dpDel != nil && dpDel.kind == plistDict && len(dpDel.dict) > 0 {
		add("custom DeviceProperties > Delete entries")
	}

	// Quirks, security, boot, APFS, output, and NVRAM overrides that automatic
	// upgrade would overwrite must fail closed as custom.
	checkStandardBool := func(want bool, path ...string) {
		if v, ok := root.lookupPath(path...).asBool(); ok && v != want {
			add("custom " + strings.Join(path, " > "))
		}
	}
	checkStandardInt := func(want int64, path ...string) {
		if v, ok := root.lookupPath(path...).asInt(); ok && v != want {
			add("custom " + strings.Join(path, " > "))
		}
	}
	checkStandardString := func(want string, path ...string) {
		if v, ok := root.lookupPath(path...).asString(); ok && !strings.EqualFold(strings.TrimSpace(v), want) {
			add("custom " + strings.Join(path, " > "))
		}
	}
	checkStandardBool(false, "Booter", "Quirks", "FixupAppleEfiImages")
	checkStandardBool(false, "Booter", "Quirks", "SetupVirtualMap")
	checkStandardBool(true, "Kernel", "Quirks", "ForceSecureBootScheme")
	checkStandardBool(true, "Kernel", "Quirks", "ProvideCurrentCpuInfo")
	// reims-util writes 0 in every new image, and newer reims-ctl starts replace it with -1.
	if v, ok := root.lookupPath("Kernel", "Quirks", "SetApfsTrimTimeout").asInt(); ok && v != 0 && v != -1 {
		add("custom Kernel > Quirks > SetApfsTrimTimeout")
	}
	checkStandardBool(false, "Misc", "Boot", "HideAuxiliary")
	checkStandardBool(true, "Misc", "Security", "AllowSetDefault")
	checkStandardInt(0, "Misc", "Security", "ScanPolicy")
	checkStandardString("Disabled", "Misc", "Security", "SecureBootModel")
	checkStandardString("Optional", "Misc", "Security", "Vault")
	checkStandardInt(-1, "UEFI", "APFS", "MinDate")
	checkStandardInt(-1, "UEFI", "APFS", "MinVersion")
	checkStandardBool(true, "UEFI", "ConnectDrivers")
	if res, ok := root.lookupPath("UEFI", "Output", "Resolution").asString(); ok {
		res = strings.TrimSpace(res)
		if res != "" && !strings.EqualFold(res, "Max") {
			add("custom UEFI > Output > Resolution")
		}
	}
	_, hasBluetooth := recordedBluetooth(root)
	*wireless = hasBluetooth
	classifyCustomNVRAM(root.lookupPath("NVRAM", "Add"), hasBluetooth, add)

	// Kernel > Add kexts must all be in the standard allowlist.
	if kAdd := root.lookupPath("Kernel", "Add"); kAdd != nil && kAdd.kind == plistArray {
		for _, item := range kAdd.arr {
			b, _ := item.get("BundlePath").asString()
			if legacyWLAN(b) {
				*wireless = true
				if !matchesReimsBundle(fs, b) {
					add("unexpected WLAN bundle " + b)
				}
			}
			if b != "" && !standardKext(b) {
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

	// UEFI > Drivers must all be in the standard allowlist and not disabled or customized.
	if drvs := root.lookupPath("UEFI", "Drivers"); drvs != nil && drvs.kind == plistArray {
		for _, item := range drvs.arr {
			p, _ := item.get("Path").asString()
			if p == "" {
				continue
			}
			low := strings.ToLower(p)
			if !standardKnownDrivers[low] {
				add("unrecognized UEFI driver " + p)
				continue
			}
			if en, ok := item.get("Enabled").asBool(); ok && !en {
				add("disabled standard UEFI driver " + p)
			}
			if low != "reimstablet.efi" && low != "openusbkbdxe.efi" {
				if args, ok := item.get("Arguments").asString(); ok && strings.TrimSpace(args) != "" {
					add("custom arguments for UEFI driver " + p)
				}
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
				if legacyWLAN(ent.Name) {
					*wireless = true
				}
				if strings.HasSuffix(strings.ToLower(ent.Name), ".kext") && (!standardKext(ent.Name) || !matchesReimsBundle(fs, ent.Name)) {
					add("unrecognized on-disk kext " + ent.Name)
				}
			}
		}
	}

	return reasons
}

func classifyCustomNVRAM(nvAdd *plistNode, hasBluetooth bool, add func(string)) {
	if nvAdd == nil || nvAdd.kind != plistDict {
		return
	}
	const (
		ocGUIGUID  = "4d1ede05-38c7-4a6a-9cc6-4bcca8b38c14"
		ocInfoGUID = "4d1fda02-38c7-4a6a-9cc6-4bcca8b30102"
	)
	appleAllowed := map[string]bool{
		"boot-args":                 true,
		"csr-active-config":         true,
		"prev-lang:kbd":             true,
		"#info (prev-lang:kbd)":     true,
		"run-efi-updater":           true,
		"systemaudiovolume":         true,
		"forcedisplayrotationinefi": true,
	}
	guiAllowed := map[string]bool{
		"defaultbackgroundcolor": true,
		"uiscale":                true,
		"efiloginhidpi":          true,
		"flagstate":              true,
	}
	for _, entry := range nvAdd.dict {
		if entry.val == nil || entry.val.kind != plistDict || len(entry.val.dict) == 0 {
			continue
		}
		guid := strings.ToLower(strings.TrimSpace(entry.key))
		switch guid {
		case strings.ToLower(AppleNVRAMGUID):
			for _, kv := range entry.val.dict {
				if hasBluetooth && (kv.key == btRecord || kv.key == btDongle || kv.key == btController) {
					continue
				}
				if !appleAllowed[strings.ToLower(kv.key)] {
					add("custom NVRAM variable " + kv.key)
				}
			}
		case ocGUIGUID:
			for _, kv := range entry.val.dict {
				if !guiAllowed[strings.ToLower(kv.key)] {
					add("custom NVRAM variable " + kv.key)
				}
			}
		case ocInfoGUID:
			for _, kv := range entry.val.dict {
				if !strings.EqualFold(kv.key, "rtc-blacklist") {
					add("custom NVRAM variable " + kv.key)
					continue
				}
				if raw, ok := kv.val.asData(); ok && len(raw) > 0 {
					add("custom NVRAM rtc-blacklist")
				}
			}
		default:
			add("custom NVRAM > Add GUID " + entry.key)
		}
	}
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
