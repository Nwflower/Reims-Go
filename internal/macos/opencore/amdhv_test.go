package opencore

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const amdTestKernel = `<key>Kernel</key><dict>
<key>Add</key><array><dict><key>BundlePath</key><string>Graft.kext</string><key>Comment</key><string>Keep graphics</string><key>Enabled</key><true/></dict></array>
<key>Patch</key><array><dict><key>Comment</key><string>Keep upstream patch</string></dict></array>
<key>Block</key><array/>
<key>Emulate</key><dict><key>Cpuid1Data</key><data>VAYFAAAAAAAAAAAAAAAAAA==</data><key>Cpuid1Mask</key><data>////AAAAAAAAAAAAAAAAAA==</data><key>DummyPowerManagement</key><false/></dict>
<key>Quirks</key><dict><key>ProvideCurrentCpuInfo</key><false/></dict>
</dict>`

const amdTestPatches = `<plist><dict><key>Kernel</key><dict><key>Patch</key><array>
<dict><key>Comment</key><string>algrey - cpuid_cores_per_package</string><key>Replace</key><data>uAAAAAAA</data><key>Enabled</key><true/></dict>
<dict><key>Comment</key><string>AMD other patch</string><key>Replace</key><data>AQID</data><key>Enabled</key><true/></dict>
</array></dict></dict></plist>`

func amdTestConfig() []byte {
	return []byte(strings.Replace(sampleConfigPlist, "<key>PlatformInfo</key>", amdTestKernel+"<key>PlatformInfo</key>", 1))
}

func TestAMDEnableUpdateDisablePreservesOtherSettings(t *testing.T) {
	original := amdTestConfig()
	enabled, saved, err := ConfigureAMD(original, []byte(amdTestPatches), 24, true, AMDConfigState{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Graft.kext", "Keep upstream patch", "iMac20,1", "Contents/MacOS/AMDHV", "amdhv_enable_svm=1", "amdhv_hv=1"} {
		if !bytes.Contains(enabled, []byte(want)) {
			t.Fatalf("missing %s", want)
		}
	}
	if bytes.Contains(enabled, []byte("amdhv_selftest=")) {
		t.Fatal("debug self-test should not be installed")
	}
	if got, _ := plistRaw(enabled, "NVRAM/Add/"+AppleNVRAMGUID+"/csr-active-config"); !strings.Contains(got, "AAAAAA==") {
		t.Fatal("SIP changed")
	}
	updated, saved, err := ConfigureAMD(enabled, []byte(amdTestPatches), 8, true, saved)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := arrayItems(updated, "Kernel/Patch")
	if len(items) != 3 {
		t.Fatalf("duplicate patches: %d", len(items))
	}
	for _, item := range items {
		if strings.Contains(item, "cpuid_cores_per_package") {
			e, _ := plistElement([]byte(item), "Replace")
			data, _ := base64.StdEncoding.DecodeString(e.text)
			if data[1] != 8 {
				t.Fatal("CPU count did not update")
			}
		}
	}
	updated, err = PatchPrevLang(updated, "zh-Hans:0")
	if err != nil {
		t.Fatal(err)
	}
	bootPath := "NVRAM/Add/" + AppleNVRAMGUID + "/boot-args"
	boot, _ := plistElement(updated, bootPath)
	updated, err = setPlistRaw(updated, bootPath, plistString(boot.text+" user_flag=1"))
	if err != nil {
		t.Fatal(err)
	}
	disabled, state, err := ConfigureAMD(updated, nil, 8, false, saved)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Original) != 0 || bytes.Contains(disabled, []byte(amdManagedComment)) || bytes.Contains(disabled, []byte("amdhv_hv=1")) {
		t.Fatal("managed settings survived disable")
	}
	for _, path := range []string{"Kernel/Emulate/Cpuid1Data", "Kernel/Emulate/Cpuid1Mask", "Kernel/Emulate/DummyPowerManagement", "Kernel/Quirks/ProvideCurrentCpuInfo"} {
		before, _ := plistRaw(original, path)
		after, _ := plistRaw(disabled, path)
		if before != after {
			t.Fatalf("not restored: %s", path)
		}
	}
	if lang, _ := ReadPrevLang(disabled); lang != "zh-Hans:0" {
		t.Fatal("language lost")
	}
	if !bytes.Contains(disabled, []byte("user_flag=1")) {
		t.Fatal("user boot argument lost")
	}
}

func TestAMDRebuildRefreshesRollbackAndRejectsUnknownPatchFormat(t *testing.T) {
	_, old, err := ConfigureAMD(amdTestConfig(), []byte(amdTestPatches), 8, true, AMDConfigState{})
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := setPlistRaw(amdTestConfig(), "Kernel/Emulate/Cpuid1Data", "<data>AQIDBA==</data>")
	if err != nil {
		t.Fatal(err)
	}
	on, fresh, err := ConfigureAMD(rebuilt, []byte(amdTestPatches), 16, true, old)
	if err != nil {
		t.Fatal(err)
	}
	off, _, err := ConfigureAMD(on, nil, 16, false, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := plistRaw(off, "Kernel/Emulate/Cpuid1Data"); got != "<data>AQIDBA==</data>" {
		t.Fatal("rebuild baseline not refreshed")
	}
	invalid := strings.Replace(amdTestPatches, "uAAAAAAA", "AQID", 1)
	if _, _, err := ConfigureAMD(rebuilt, []byte(invalid), 8, true, AMDConfigState{}); err == nil {
		t.Fatal("unsupported latest patch accepted")
	}
	manual := bytes.Replace(amdTestConfig(), []byte("Graft.kext"), []byte("AMDHV.kext"), 1)
	if _, _, err := ConfigureAMD(manual, []byte(amdTestPatches), 8, true, AMDConfigState{}); err == nil {
		t.Fatal("manual hypervisor overwritten")
	}
}

func TestEFIFileCreationAndReplacement(t *testing.T) {
	image := filepath.Join(t.TempDir(), "efi.img")
	if err := os.WriteFile(image, buildSyntheticRawOpenCore(t, []byte(sampleConfigPlist)), 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"EFI/OC/Kexts/AMDHV.kext/Contents/Info.plist":  []byte("info"),
		"EFI/OC/Kexts/AMDHV.kext/Contents/MacOS/AMDHV": bytes.Repeat([]byte{0xa5}, 19000),
		"EFI/OC/AMDHV-LICENSE.txt":                     []byte("MIT attribution"),
	}
	for i := 0; i < 2; i++ {
		if err := writeImageFiles(image, files); err != nil {
			t.Fatal(err)
		}
		d, _, err := openDisk(image, false)
		if err != nil {
			t.Fatal(err)
		}
		esp, err := findESPStart(d)
		if err != nil {
			t.Fatal(err)
		}
		fs, err := openFAT32(d, esp)
		if err != nil {
			t.Fatal(err)
		}
		for path, want := range files {
			got, _, err := fs.readFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("read %s: %v", path, err)
			}
		}
		_ = d.Close()
	}
	if err := writeImageFiles(image, map[string][]byte{"../outside": {1}}); err == nil {
		t.Fatal("unsafe path accepted")
	}
}
