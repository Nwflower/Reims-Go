package opencore

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordedBluetoothOnlyRemovesOwnedSettings(t *testing.T) {
	root := newDictNode()
	vars := root.ensureDict("NVRAM", "Add", AppleNVRAMGUID)
	vars.set(btController, newDataNode(make([]byte, 14)))
	vars.set(btDongle, newDataNode([]byte{0}))
	vars.set("boot-args", newStringNode(btSets+" keepsyms=1 "+btUSB+" -v"))
	record := "Add: " + btController + " " + btDongle + " " + btUSB + " Delete: " + btController + " " + btDongle
	vars.set(btRecord, newStringNode(record))
	del := newArrayNode(newStringNode(btController), newStringNode("boot-args"), newStringNode(btDongle))
	root.ensureDict("NVRAM", "Delete").set(AppleNVRAMGUID, del)
	if _, ok := recordedBluetooth(root); !ok {
		t.Fatal("legacy record rejected")
	}
	vars.set(btDongle, newDataNode([]byte{1}))
	if _, ok := recordedBluetooth(root); ok {
		t.Fatal("nonstandard data accepted")
	}
	vars.set(btDongle, newDataNode([]byte{0}))
	vars.set(btRecord, newStringNode(record+" user-key"))
	if _, ok := recordedBluetooth(root); ok {
		t.Fatal("foreign deletion accepted")
	}
	vars.set(btRecord, newStringNode(record))
	removeRecordedBluetooth(root)
	args, _ := vars.get("boot-args").asString()
	if args != "keepsyms=1 -v" || len(del.arr) != 1 || del.arr[0].str != "boot-args" || vars.get(btRecord) != nil || vars.get(btController) != nil || vars.get(btDongle) != nil {
		t.Fatal("unexpected NVRAM edit")
	}
}

func TestLegacyWirelessIdentity(t *testing.T) {
	for _, v := range []string{"", "11", "12", "13", "14", "15"} {
		for _, suffix := range []string{"", "Awdl"} {
			if !legacyWLAN("ReimsWlan" + v + suffix + ".kext") {
				t.Fatal(v, suffix)
			}
		}
	}
	for _, name := range []string{"ReimsWlan16.kext", "ReimsWlanOther.kext", "ReimsWlan11Awdl.kext/Contents", "User.kext"} {
		if standardKext(name) {
			t.Fatal(name)
		}
	}
	for _, id := range []string{"ai.aneesiqbal.ReimsWlan15Awdl", "com.example.Custom"} {
		dir := t.TempDir()
		wlan := writeMockKextBundle(t, dir, "ReimsWlan15Awdl.kext", id, "ReimsWlan", nil)
		image := filepath.Join(dir, "test.img")
		if err := BuildESP(BuildOptions{OpenCoreDir: writeMockOpenCoreDir(t), ExtraKexts: []KextSpec{{Path: wlan}}}, image); err != nil {
			t.Fatal(err)
		}
		st, err := InspectVirtualSMC(image)
		if err != nil || !st.LegacyWireless || (st.Classification == EFIClassStandard) != strings.HasPrefix(id, "ai.aneesiqbal.") {
			t.Fatalf("%+v %v", st, err)
		}
	}
}
