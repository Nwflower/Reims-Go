package reims

import (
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
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("disk = \"disk.qcow2\"\n"), 0o644); err != nil {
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
