package opencore

import (
	"bytes"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

// These are the six Darwin-specific WLAN drivers and their AWDL variants.
// Match the full bundle name so unrelated wireless extensions stay custom.
func legacyWLAN(name string) bool {
	stem, ok := strings.CutSuffix(strings.ToLower(name), ".kext")
	if !ok {
		return false
	}
	switch strings.TrimSuffix(stem, "awdl") {
	case "reimswlan", "reimswlan11", "reimswlan12", "reimswlan13", "reimswlan14", "reimswlan15":
		return true
	}
	return false
}

func matchesReimsBundle(fs *diskfs.FAT32, name string) bool {
	if !legacyWLAN(name) && !strings.EqualFold(name, "Graft.kext") && !strings.EqualFold(name, "ReimsGraphics.kext") && !strings.EqualFold(name, "RgfxGate.kext") {
		return true
	}
	raw, err := fs.ReadFile("EFI/OC/Kexts/" + name + "/Contents/Info.plist")
	if err != nil {
		return false
	}
	info, err := parsePlistDoc(raw)
	if err != nil {
		return false
	}
	id, _ := info.get("CFBundleIdentifier").asString()
	return strings.EqualFold(id, "ai.aneesiqbal."+name[:len(name)-len(".kext")])
}

const (
	btRecord     = "#INFO (added by reims-ctl for Bluetooth)"
	btController = "bluetoothInternalControllerInfo"
	btDongle     = "bluetoothExternalDongleFailed"
	btUSB        = "bt-transport-override=0"
	btSets       = "bt_pcie_srs=1"
)

type bluetoothEdits struct {
	added   map[string]bool
	deleted map[string]bool
}

// The controller records ownership separately for Add and Delete. Reject
// unknown tokens and nonstandard data rather than deleting user settings.
func recordedBluetooth(root *plistNode) (bluetoothEdits, bool) {
	vars := root.lookupPath("NVRAM", "Add", AppleNVRAMGUID)
	text, ok := vars.get(btRecord).asString()
	fields := strings.Fields(text)
	edits := bluetoothEdits{map[string]bool{}, map[string]bool{}}
	if !ok || len(fields) < 2 || fields[0] != "Add:" {
		return edits, false
	}
	deleting := false
	for _, key := range fields[1:] {
		if key == "Delete:" && !deleting {
			deleting = true
			continue
		}
		if key != btController && key != btDongle && key != "boot-args" && (deleting || (key != btUSB && key != btSets)) {
			return edits, false
		}
		if deleting {
			edits.deleted[key] = true
		} else {
			edits.added[key] = true
		}
	}
	if !deleting {
		return edits, false
	}
	for key, n := range map[string]int{btController: 14, btDongle: 1} {
		if !edits.added[key] && vars.get(key) == nil {
			continue
		}
		raw, ok := vars.get(key).asData()
		if !ok || !edits.added[key] || !bytes.Equal(raw, make([]byte, n)) {
			return edits, false
		}
	}
	args, _ := vars.get("boot-args").asString()
	if tokens := strings.Fields(args); len(tokens) > 0 && tokens[0] == btSets {
		edits.added[btSets] = true
	}
	return edits, true
}

func removeRecordedBluetooth(root *plistNode) {
	edits, ok := recordedBluetooth(root)
	if !ok {
		return
	}
	vars := root.lookupPath("NVRAM", "Add", AppleNVRAMGUID)
	vars.deleteKey(btRecord)
	for _, key := range []string{btController, btDongle} {
		if edits.added[key] {
			vars.deleteKey(key)
		}
	}
	if args, ok := vars.get("boot-args").asString(); ok {
		var keep []string
		for _, arg := range strings.Fields(args) {
			if (arg != btUSB && arg != btSets) || !edits.added[arg] {
				keep = append(keep, arg)
			}
		}
		if len(keep) == 0 && edits.added["boot-args"] {
			vars.deleteKey("boot-args")
		} else {
			vars.set("boot-args", newStringNode(strings.Join(keep, " ")))
		}
	}
	del := root.lookupPath("NVRAM", "Delete", AppleNVRAMGUID)
	if del == nil || del.kind != plistArray {
		return
	}
	keep := del.arr[:0]
	for _, entry := range del.arr {
		key, _ := entry.asString()
		if !edits.deleted[key] {
			keep = append(keep, entry)
		}
	}
	del.arr = keep
}
