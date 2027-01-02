package reims

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/pelletier/go-toml/v2"
)

func writeTestVMConfig(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	contents := fmt.Sprintf("name = %q\ndisk = \"disk.qcow2\"\n", filepath.Base(dir))
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(contents), 0o644); err != nil {
		t.Fatalf("write vm.toml: %v", err)
	}
}

func writeTestRegistry(t *testing.T, dataRoot string, entries []registeredVMEntry) string {
	t.Helper()
	regDir := filepath.Join((&config.Config{DataRoot: dataRoot}).XDGConfigDir(), "reims-ctl")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}
	raw, err := toml.Marshal(registeredVMRegistry{VMs: entries})
	if err != nil {
		t.Fatalf("marshal registry: %v", err)
	}
	path := filepath.Join(regDir, "vms.toml")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	return path
}

func TestRelocateRegisteredVMs_WithPreviousRootAndExternalVM(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old-data")
	newRoot := filepath.Join(base, "new-data")
	externalDir := filepath.Join(base, "external-vm")

	newVMDir := filepath.Join((&config.Config{DataRoot: newRoot}).XDGDataDir(), "reims-ctl", "vms", "macos-tahoe")
	writeTestVMConfig(t, newVMDir)
	writeTestVMConfig(t, externalDir)

	oldVMDir := filepath.Join((&config.Config{DataRoot: oldRoot}).XDGDataDir(), "reims-ctl", "vms", "macos-tahoe")
	writeTestRegistry(t, newRoot, []registeredVMEntry{
		{Name: "macos-tahoe", Dir: oldVMDir},
		{Name: "external", Dir: externalDir},
	})

	updated, err := RelocateRegisteredVMs(newRoot, oldRoot)
	if err != nil {
		t.Fatalf("RelocateRegisteredVMs: %v", err)
	}
	if updated != 1 {
		t.Fatalf("updated = %d, want 1", updated)
	}

	vms, err := ListRegisteredVMs(newRoot)
	if err != nil {
		t.Fatalf("ListRegisteredVMs: %v", err)
	}
	if len(vms) != 2 {
		t.Fatalf("got %d vms, want 2", len(vms))
	}
	if !samePathString(vms[0].Directory, newVMDir) {
		t.Fatalf("relocated dir = %q, want %q", vms[0].Directory, newVMDir)
	}
	if !samePathString(vms[1].Directory, externalDir) {
		t.Fatalf("external dir = %q, want %q", vms[1].Directory, externalDir)
	}

	// Second call must be a no-op.
	updated, err = RelocateRegisteredVMs(newRoot, oldRoot)
	if err != nil {
		t.Fatalf("second RelocateRegisteredVMs: %v", err)
	}
	if updated != 0 {
		t.Fatalf("second updated = %d, want 0", updated)
	}
}

func TestRelocateRegisteredVMs_FallbackWithUnknownSourceRoot(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	base := t.TempDir()
	missingOldRoot := filepath.Join(base, "gone-data")
	newRoot := filepath.Join(base, "moved-data")

	newVMDir := filepath.Join((&config.Config{DataRoot: newRoot}).XDGDataDir(), "reims-ctl", "vms", "mac-dev")
	writeTestVMConfig(t, newVMDir)

	oldVMDir := filepath.Join((&config.Config{DataRoot: missingOldRoot}).XDGDataDir(), "reims-ctl", "vms", "mac-dev")
	for name, previousRoot := range map[string]string{
		"unrecorded":  "",
		"overwritten": filepath.Join(base, "unrelated-data"),
	} {
		t.Run(name, func(t *testing.T) {
			writeTestRegistry(t, newRoot, []registeredVMEntry{{Name: "mac-dev", Dir: oldVMDir}})
			updated, err := RelocateRegisteredVMs(newRoot, previousRoot)
			if err != nil || updated != 1 {
				t.Fatalf("RelocateRegisteredVMs = %d, %v, want 1, nil", updated, err)
			}
			vms, err := ListRegisteredVMs(newRoot)
			if err != nil || len(vms) != 1 || !samePathString(vms[0].Directory, newVMDir) {
				t.Fatalf("ListRegisteredVMs = %+v, %v, want dir %q", vms, err, newVMDir)
			}
		})
	}
}

func TestRelocateRegisteredVMs_FallbackChecksVMNameAndRetainsMetadata(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old-data")
	newRoot := filepath.Join(base, "new-data")
	oldVMs := filepath.Join((&config.Config{DataRoot: oldRoot}).XDGDataDir(), "reims-ctl", "vms")
	newVMs := filepath.Join((&config.Config{DataRoot: newRoot}).XDGDataDir(), "reims-ctl", "vms")
	oldMoved, oldOther := filepath.Join(oldVMs, "moved"), filepath.Join(oldVMs, "other")
	newMoved, newOther := filepath.Join(newVMs, "moved"), filepath.Join(newVMs, "other")
	writeTestVMConfig(t, newMoved)
	writeTestVMConfig(t, newOther)
	path := writeTestRegistry(t, newRoot, nil)
	raw := fmt.Sprintf("schema = 2\n[[vm]]\nname = 'moved'\ndir = '%s'\nlabel = 'retain'\n[[vm]]\nname = 'external'\ndir = '%s'\n", oldMoved, oldOther)
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	updated, err := RelocateRegisteredVMs(newRoot, "")
	if err != nil || updated != 1 {
		t.Fatalf("RelocateRegisteredVMs = %d, %v, want 1, nil", updated, err)
	}
	vms, err := ListRegisteredVMs(newRoot)
	if err != nil || len(vms) != 2 || vms[0].Directory != newMoved || vms[1].Directory != oldOther {
		t.Fatalf("ListRegisteredVMs = %+v, %v, want moved VM and unchanged external VM", vms, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var metadata struct {
		Schema int `toml:"schema"`
		VMs    []struct {
			Label string `toml:"label"`
		} `toml:"vm"`
	}
	if err := toml.Unmarshal(contents, &metadata); err != nil || metadata.Schema != 2 || len(metadata.VMs) != 2 || metadata.VMs[0].Label != "retain" {
		t.Fatalf("registry lost metadata: %s (%v)", contents, err)
	}
}

func TestRelocateRegisteredVMs_PreservesUnmountedExternalVM(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old-data")
	newRoot := filepath.Join(base, "new-data")

	// A leftover default VM folder shares the same name as an unmounted external VM.
	leftoverDefault := filepath.Join((&config.Config{DataRoot: newRoot}).XDGDataDir(), "reims-ctl", "vms", "work-mac")
	writeTestVMConfig(t, leftoverDefault)

	unmountedExternal := filepath.Join(base, "offline-drive", "work-mac")
	writeTestRegistry(t, newRoot, []registeredVMEntry{
		{Name: "work-mac", Dir: unmountedExternal},
	})

	for _, prev := range []string{oldRoot, ""} {
		updated, err := RelocateRegisteredVMs(newRoot, prev)
		if err != nil {
			t.Fatalf("RelocateRegisteredVMs(prev=%q): %v", prev, err)
		}
		if updated != 0 {
			t.Fatalf("RelocateRegisteredVMs(prev=%q) updated = %d, want 0", prev, updated)
		}
		vms, err := ListRegisteredVMs(newRoot)
		if err != nil {
			t.Fatalf("ListRegisteredVMs: %v", err)
		}
		if len(vms) != 1 || !samePathString(vms[0].Directory, unmountedExternal) {
			t.Fatalf("prev=%q overwrote external VM dir: got %+v, want %q", prev, vms, unmountedExternal)
		}
	}
}

func TestNativeStoppedInventoryAndLogs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "external")
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{"vm.toml": "name='dev'\nprofile='q35-x86_64'\ndisk='disk.img'\n[q35]\nopencore='oc.img'", "oc.img": "oc", "disk.img": "disk", "logs/qemu.log": "qemu", "logs/serial.log": "serial"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := Client{registryDir: filepath.Dir(writeTestRegistry(t, root, []registeredVMEntry{{Name: "dev", Dir: dir}}))}
	if rows, err := c.List(t.Context()); err != nil || len(rows) != 1 || rows[0].State != "stopped" {
		t.Fatal(rows, err)
	}
	if rows, err := c.ListRaw(t.Context()); err != nil || len(rows) != 1 || rows[0]["dir"] != dir {
		t.Fatal(rows, err)
	}
	for serial, want := range map[bool]string{false: "qemu", true: "serial"} {
		if got, err := c.ReadLogs(t.Context(), "dev", serial); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(t.Context()); err == nil {
		t.Fatal("guessed state of runtime-owned VM")
	}
}
