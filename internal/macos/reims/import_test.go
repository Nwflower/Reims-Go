package reims

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeImportableVM makes a minimal reims-ctl VM directory: vm.toml naming
// the VM and the system disk it refers to.
func writeImportableVM(t *testing.T, dir, name, disk string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	contents := fmt.Sprintf("name = %q\ndisk = %q\n", name, disk)
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(contents), 0o644); err != nil {
		t.Fatalf("write vm.toml: %v", err)
	}
	diskPath := disk
	if !filepath.IsAbs(diskPath) {
		diskPath = filepath.Join(dir, diskPath)
	}
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
		t.Fatalf("mkdir disk dir: %v", err)
	}
	if err := os.WriteFile(diskPath, nil, 0o644); err != nil {
		t.Fatalf("write disk: %v", err)
	}
}

func TestRegisterVMDirectory_AppendsAndKeepsExistingEntries(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	dataRoot := t.TempDir()
	base := t.TempDir()
	oldDir := filepath.Join(base, "old-vm")
	writeImportableVM(t, oldDir, "old-vm", "disk.qcow2")
	writeTestRegistry(t, dataRoot, []registeredVMEntry{{Name: "old-vm", Dir: oldDir}})

	newDir := filepath.Join(base, "imported")
	writeImportableVM(t, newDir, "imported", "sub/disk.qcow2")

	got, err := RegisterVMDirectory(dataRoot, newDir)
	if err != nil {
		t.Fatalf("RegisterVMDirectory: %v", err)
	}
	if got.Name != "imported" || !samePathString(got.Directory, newDir) {
		t.Fatalf("got %+v, want name imported dir %s", got, newDir)
	}

	vms, err := ListRegisteredVMs(dataRoot)
	if err != nil {
		t.Fatalf("ListRegisteredVMs: %v", err)
	}
	if len(vms) != 2 || vms[0].Name != "old-vm" || vms[1].Name != "imported" {
		t.Fatalf("registry holds %+v, want old-vm and imported", vms)
	}
}

func TestRegisterVMDirectory_KeepsForeignRegistryFields(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	dataRoot := t.TempDir()
	regDir := registryDirForDataRoot(dataRoot)
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}
	raw := "foreign_field = \"keep\"\n\n[[vm]]\nname = \"old-vm\"\ndir = 'C:\\not-open\\old-vm'\n"
	regPath := filepath.Join(regDir, "vms.toml")
	if err := os.WriteFile(regPath, []byte(raw), 0o644); err != nil {
		t.Fatalf("write registry: %v", err)
	}

	newDir := filepath.Join(t.TempDir(), "imported")
	writeImportableVM(t, newDir, "imported", "disk.qcow2")
	if _, err := RegisterVMDirectory(dataRoot, newDir); err != nil {
		t.Fatalf("RegisterVMDirectory: %v", err)
	}

	out, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read registry: %v", err)
	}
	for _, want := range []string{"foreign_field", "old-vm", "imported"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("registry lost %q:\n%s", want, out)
		}
	}
}

func TestRegisterVMDirectory_RejectsBadDirectories(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	base := t.TempDir()

	t.Run("no vm.toml", func(t *testing.T) {
		dir := filepath.Join(base, "empty")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if _, err := RegisterVMDirectory(t.TempDir(), dir); err == nil || !strings.Contains(err.Error(), "no vm.toml") {
			t.Fatalf("want no vm.toml error, got %v", err)
		}
	})

	t.Run("missing disk", func(t *testing.T) {
		dir := filepath.Join(base, "missing-disk")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("name = \"broken\"\ndisk = \"disk.qcow2\"\n"), 0o644); err != nil {
			t.Fatalf("write vm.toml: %v", err)
		}
		if _, err := RegisterVMDirectory(t.TempDir(), dir); err == nil || !strings.Contains(err.Error(), "system disk") {
			t.Fatalf("want disk error, got %v", err)
		}
	})

	t.Run("duplicate name", func(t *testing.T) {
		dataRoot := t.TempDir()
		first := filepath.Join(base, "first")
		writeImportableVM(t, first, "same-name", "disk.qcow2")
		if _, err := RegisterVMDirectory(dataRoot, first); err != nil {
			t.Fatalf("first import: %v", err)
		}
		second := filepath.Join(base, "second")
		writeImportableVM(t, second, "same-name", "disk.qcow2")
		if _, err := RegisterVMDirectory(dataRoot, second); err == nil || !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("want duplicate name error, got %v", err)
		}
	})

	t.Run("duplicate directory", func(t *testing.T) {
		dataRoot := t.TempDir()
		dir := filepath.Join(base, "registered")
		writeImportableVM(t, dir, "imported", "disk.qcow2")
		writeTestRegistry(t, dataRoot, []registeredVMEntry{{Name: "other-name", Dir: dir}})
		if _, err := RegisterVMDirectory(dataRoot, dir); err == nil || !strings.Contains(err.Error(), "already registered as") {
			t.Fatalf("want duplicate directory error, got %v", err)
		}
	})

	t.Run("duplicate name ignoring case", func(t *testing.T) {
		dataRoot := t.TempDir()
		first := filepath.Join(base, "case-first")
		writeImportableVM(t, first, "foo", "disk.qcow2")
		if _, err := RegisterVMDirectory(dataRoot, first); err != nil {
			t.Fatalf("first import: %v", err)
		}
		second := filepath.Join(base, "case-second")
		writeImportableVM(t, second, "Foo", "disk.qcow2")
		if _, err := RegisterVMDirectory(dataRoot, second); err == nil || !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("want case-insensitive duplicate error, got %v", err)
		}
	})

	t.Run("unusable name", func(t *testing.T) {
		for i, name := range []string{"a/b", "-f", "a b", "名字", strings.Repeat("x", 65)} {
			dir := filepath.Join(base, fmt.Sprintf("bad-name-%d", i))
			writeImportableVM(t, dir, name, "disk.qcow2")
			if _, err := RegisterVMDirectory(t.TempDir(), dir); err == nil || !strings.Contains(err.Error(), "cannot be a VM name") {
				t.Fatalf("name %q: want name error, got %v", name, err)
			}
		}
	})
}
