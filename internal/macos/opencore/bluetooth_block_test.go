package opencore

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bluetoothFamilyIdentifier = "com.apple.iokit.IOBluetoothFamily"

// freshVMConfigPlist is what a new VM starts from: the runtime's OpenCore
// template. PlatformInfo claims iMac20,1 (a model with built-in Broadcom UART
// Bluetooth) while Kernel > Block holds only the stock placeholder rule.
const freshVMConfigPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Kernel</key>
	<dict>
		<key>Add</key>
		<array/>
		<key>Block</key>
		<array>
			<dict>
				<key>Arch</key>
				<string>Any</string>
				<key>Comment</key>
				<string></string>
				<key>Enabled</key>
				<false/>
				<key>Identifier</key>
				<string></string>
				<key>MaxKernel</key>
				<string></string>
				<key>MinKernel</key>
				<string></string>
				<key>Strategy</key>
				<string>Disable</string>
			</dict>
		</array>
		<key>Quirks</key>
		<dict>
			<key>AppleXcpmCfgLock</key>
			<true/>
			<key>DisableIoMapperMapping</key>
			<true/>
		</dict>
	</dict>
	<key>NVRAM</key>
	<dict>
		<key>Add</key>
		<dict>
			<key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key>
			<dict>
				<key>boot-args</key>
				<string>keepsyms=1 tlbto_us=0 vti=9</string>
				<key>prev-lang:kbd</key>
				<data>
				ZW4tVVM6MA==
				</data>
			</dict>
		</dict>
		<key>Delete</key>
		<dict>
			<key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key>
			<array>
				<string>boot-args</string>
			</array>
		</dict>
	</dict>
	<key>PlatformInfo</key>
	<dict>
		<key>Generic</key>
		<dict>
			<key>SystemProductName</key>
			<string>iMac20,1</string>
		</dict>
	</dict>
</dict>
</plist>
`

type kernelBlockRule struct {
	identifier, strategy string
	enabled              bool
}

// kernelBlockRules decodes Kernel > Block from an OpenCore XML config.plist.
func kernelBlockRules(t *testing.T, cfg []byte) []kernelBlockRule {
	t.Helper()
	root, err := parsePlistTree(cfg)
	if err != nil {
		t.Fatalf("parse config.plist: %v\n%s", err, cfg)
	}
	_, kernel := dictLookup(findRootDict(root), "Kernel")
	_, block := dictLookup(kernel, "Block")
	if block == nil || block.name != "array" {
		t.Fatalf("config.plist has no Kernel > Block array:\n%s", cfg)
	}
	var rules []kernelBlockRule
	for _, entry := range block.children {
		if entry.name != "dict" {
			continue
		}
		var rule kernelBlockRule
		if _, v := dictLookup(entry, "Identifier"); v != nil {
			rule.identifier = v.text
		}
		if _, v := dictLookup(entry, "Strategy"); v != nil {
			rule.strategy = v.text
		}
		if _, v := dictLookup(entry, "Enabled"); v != nil {
			rule.enabled = v.name == "true"
		}
		rules = append(rules, rule)
	}
	return rules
}

// excludesBluetoothFamily reports whether rules keep IOBluetoothFamily out of
// the kernel cache. Strategy must be Exclude: the default Disable only fails
// the kmod startup code, which does nothing to Apple drivers that macOS 26
// ships inside the Kernel Collection.
func excludesBluetoothFamily(rules []kernelBlockRule) bool {
	for _, rule := range rules {
		if rule.identifier == bluetoothFamilyIdentifier && rule.strategy == "Exclude" && rule.enabled {
			return true
		}
	}
	return false
}

// TestNewVMOpenCoreExcludesBluetoothFamily reproduces
// https://github.com/Nwflower/Reims-Go/issues/299. On a fresh VM, macOS pairs
// the iMac20,1 SMBIOS with a Broadcom UART Bluetooth controller the VM does
// not have: bluetoothd exits on /dev/cu.BLTH, launchd respawns it every ~31 s
// (KeepAlive SuccessfulExit=false), and the guest panics in
// pmap_page_protect. PatchImagePrevLang is the per-VM OpenCore sync the client
// runs at creation and replays after every image rebuild, so it is the last
// writer before the first boot and must leave the Bluetooth family excluded.
func TestNewVMOpenCoreExcludesBluetoothFamily(t *testing.T) {
	const syncLang = "zh-Hans:0"
	for _, tc := range []struct {
		name     string
		template string // prev-lang:kbd the template ships with
	}{
		{name: "language changes", template: "en-US:0"},
		{name: "language already matches", template: syncLang},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plist := strings.Replace(freshVMConfigPlist, "ZW4tVVM6MA==", base64.StdEncoding.EncodeToString([]byte(tc.template)), 1)
			image := filepath.Join(t.TempDir(), "opencore.img")
			if err := os.WriteFile(image, buildSyntheticRawOpenCore(t, []byte(plist)), 0o644); err != nil {
				t.Fatalf("write OpenCore image: %v", err)
			}

			changed, err := PatchImagePrevLang(context.Background(), image, syncLang, "", nil)
			if err != nil || !changed {
				t.Fatalf("PatchImagePrevLang(fresh image) = (%v, %v), want (true, nil)", changed, err)
			}
			cfg, err := ReadConfigPlist(image)
			if err != nil {
				t.Fatalf("read patched config.plist: %v", err)
			}
			rules := kernelBlockRules(t, cfg)
			if !excludesBluetoothFamily(rules) {
				t.Fatalf("fresh VM OpenCore config.plist leaves the phantom Bluetooth controller in the kernel cache; Kernel > Block = %+v\nwant an enabled rule with Identifier=%s and Strategy=Exclude (Reims-Go#299)", rules, bluetoothFamilyIdentifier)
			}
			if len(rules) != 2 {
				t.Fatalf("Kernel > Block = %+v, want the template's own rule kept next to the Bluetooth rule", rules)
			}

			// The sync replays before every start: with the rule in place it must be a no-op.
			changed, err = PatchImagePrevLang(context.Background(), image, syncLang, "", nil)
			if err != nil || changed {
				t.Fatalf("replayed PatchImagePrevLang = (%v, %v), want (false, nil)", changed, err)
			}
			if cfg, err = ReadConfigPlist(image); err != nil {
				t.Fatalf("re-read config.plist: %v", err)
			}
			if rules = kernelBlockRules(t, cfg); len(rules) != 2 || !excludesBluetoothFamily(rules) {
				t.Fatalf("Kernel > Block after replay = %+v, want exactly one Bluetooth rule", rules)
			}
		})
	}
}
