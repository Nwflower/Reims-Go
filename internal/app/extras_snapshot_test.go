package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestParseDiskSnapshotsJSON(t *testing.T) {
	raw := []byte(`{
		"format": "qcow2",
		"snapshots": [
			{"id": "1", "name": "before-ota", "vm-state-size": 0, "date-sec": 1764400000},
			{"id": "2", "name": "clean-xcode", "vm-state-size": 0, "date-sec": 1764403600}
		]
	}`)
	fmtName, snaps, err := reims.ParseDiskSnapshotsJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if fmtName != "qcow2" || len(snaps) != 2 || snaps[0].Name != "before-ota" || snaps[1].CreatedAt != 1764403600 {
		t.Fatalf("unexpected snapshots: format=%q snaps=%+v", fmtName, snaps)
	}
}

func TestSanitizeVMNoteAndStorageBreakdown(t *testing.T) {
	if got := sanitizeVMNote("  Xcode 26\nBuilder  "); got != "Xcode 26 Builder" {
		t.Fatalf("sanitizeVMNote = %q", got)
	}
	root := t.TempDir()
	vms := filepath.Join(root, "vms")
	inst := filepath.Join(root, "installers")
	imgs := filepath.Join(root, "images")
	rtDir := filepath.Join(root, "runtimes")
	_ = os.MkdirAll(filepath.Join(vms, "mac-a"), 0o755)
	_ = os.MkdirAll(filepath.Join(vms, "mac-b"), 0o755)
	_ = os.MkdirAll(inst, 0o755)
	_ = os.MkdirAll(filepath.Join(imgs, "arm64"), 0o755)
	_ = os.MkdirAll(filepath.Join(imgs, "data-disk-extra"), 0o755)
	_ = os.MkdirAll(rtDir, 0o755)
	_ = os.MkdirAll(filepath.Join(root, "cache"), 0o755)
	_ = os.WriteFile(filepath.Join(vms, "mac-a", "disk.qcow2"), make([]byte, 200), 0o644)
	_ = os.WriteFile(filepath.Join(vms, "mac-b", "disk.qcow2"), make([]byte, 500), 0o644)
	_ = os.WriteFile(filepath.Join(inst, "tahoe.img"), make([]byte, 1000), 0o644)
	_ = os.WriteFile(filepath.Join(imgs, "arm64", "UniversalMac.ipsw"), make([]byte, 2000), 0o644)
	_ = os.WriteFile(filepath.Join(imgs, "cow-clone.qcow2"), make([]byte, 500), 0o644)
	_ = os.WriteFile(filepath.Join(imgs, "data-disk-extra", "data.qcow2"), make([]byte, 300), 0o644)
	_ = os.WriteFile(filepath.Join(rtDir, "qemu.exe"), make([]byte, 300), 0o644)
	_ = os.WriteFile(filepath.Join(root, "cache", "download.tmp"), make([]byte, 75), 0o644)
	_ = os.WriteFile(filepath.Join(root, "reims-go.json"), make([]byte, 25), 0o644)

	if err := os.MkdirAll(filepath.Join(vms, ".locks"), 0o700); err != nil {
		t.Fatal(err)
	}
	bd := computeStorageBreakdown(root, vms, inst, imgs)
	if bd.VMsBytes != 1500 || bd.InstallersBytes != 1000 || bd.ImagesBytes != 2000 || bd.RuntimesBytes != 400 || bd.TotalBytes != 4900 {
		t.Fatalf("breakdown = %+v", bd)
	}
	if len(bd.VMs) != 2 || bd.VMs[0].Name != "mac-b" || bd.VMs[0].Bytes != 500 {
		t.Fatalf("VMs order = %+v", bd.VMs)
	}
}

func TestStateVMMetadataUsesPolledDirectory(t *testing.T) {
	items := []driver.VMListItem{
		{Name: "same", DriverID: driver.BuiltinReimsMacOSDriverID, Dir: t.TempDir()},
		{Name: "same", DriverID: "other", Dir: t.TempDir()},
		{Name: "unresolved"},
	}
	for i, note := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(items[i].Dir, vmNoteFileName), []byte(note+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := reims.WriteReleaseRecord(items[i].Dir, "tahoe"); err != nil {
			t.Fatal(err)
		}
	}
	vms := stateVMs(items, false)
	if vms[0].Note != "first" || vms[0].MacOSVersion != "tahoe" || vms[1].Note != "second" || vms[1].MacOSVersion != "" || vms[2].Note != "" {
		t.Fatalf("unexpected metadata: %+v", vms)
	}
	raw, err := json.Marshal(vms[0])
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil || row["name"] != "same" || row["note"] != "first" || row["macos_version"] != "tahoe" {
		t.Fatalf("window VM row = %s, err=%v", raw, err)
	}
	if stale := stateVMs(items, true)[0]; stale.Name != "same" || stale.Note != "" || stale.MacOSVersion != "" {
		t.Fatalf("migration should only use cached inventory: %+v", stale)
	}
}
