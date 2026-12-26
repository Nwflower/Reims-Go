package vmmdriver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestCreateAndCloneNeverClaimExistingDirectory(t *testing.T) {
	data := t.TempDir()
	d := Options{DataRoot: func() string { return data }}.NewDriver()
	defer d.Close()
	kernel, _, disk, _, _ := makeTestBootFiles(t)
	req := driver.CreateRequest{Name: "source", Options: map[string]any{"kernel": kernel, "disk": disk, "auto_cloud_init": false}}
	if err := d.Create(t.Context(), req, nil, nil); err != nil {
		t.Fatal(err)
	}
	req.Name = "target"
	dir := filepath.Join(d.vmsRoot(), req.Name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.Create(t.Context(), req, nil, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("create in empty directory = %v", err)
	}
	files := map[string]string{driver.OwnerMarkerFile: "other-driver", "disk.raw": "user data"}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	req.Dir = dir
	if err := d.Create(t.Context(), req, nil, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("create in foreign directory = %v", err)
	}
	if _, err := d.CloneCoWWithInfo(t.Context(), "source", req.Name, nil, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("clone into foreign directory = %v", err)
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, configFilename)); !os.IsNotExist(err) {
		t.Fatalf("unexpected VM record in foreign directory: %v", err)
	}
}

func TestCreateRollbackRemovesOnlyOwnedPaths(t *testing.T) {
	data := t.TempDir()
	kernel, _, disk, _, _ := makeTestBootFiles(t)
	dir := filepath.Join(data, filepath.FromSlash(VMRoot), "guest")
	d := Options{DataRoot: func() string { return data }}.NewDriver()
	defer d.Close()
	req := driver.CreateRequest{Name: "guest", Options: map[string]any{"kernel": kernel, "disk": disk, "convert_qcow2": true}}
	if err := d.Create(t.Context(), req, nil, nil); err == nil {
		t.Fatal("converted an invalid qcow2 disk")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("failed conversion left VM directory: %v", err)
	}

	// Simulate another writer after mkdir, before the marker is written.
	// A directory at the config path forces failure after seed generation.
	conflict := filepath.Join(dir, configFilename)
	sentinel := filepath.Join(conflict, "foreign")
	d.opts.DriverIDFunc = func() string {
		if err := os.Mkdir(conflict, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sentinel, []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
		return DriverID
	}
	req.Options["convert_qcow2"] = false
	t.Setenv("HOME", data)
	t.Setenv("USERPROFILE", data)
	if err := d.Create(t.Context(), req, nil, nil); err == nil {
		t.Fatal("create succeeded despite a conflicting VM record")
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "preserve" {
		t.Fatalf("foreign file lost: %q, %v", raw, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != configFilename {
		t.Fatalf("rollback left uncommitted files: %v, %v", entries, err)
	}
	if raw, err := os.ReadFile(disk); err != nil || string(raw) != "fake-raw-disk" {
		t.Fatalf("external disk damaged: %q, %v", raw, err)
	}
}

func TestCreateVMDirectoryRejectsEscapes(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, filepath.FromSlash(VMRoot))
	outside := t.TempDir()
	for _, dir := range []string{root, filepath.Join(root, "nested", "guest"), filepath.Join(root, "..", "escape"), filepath.Join(outside, "guest")} {
		if _, err := CreateVMDirectory(data, VMRoot, "guest", dir); err == nil {
			t.Fatalf("accepted unsafe VM directory %q", dir)
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := CreateVMDirectory(data, VMRoot, "guest", filepath.Join(link, "guest")); err == nil {
		t.Fatal("created VM through an escaping symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "guest")); !os.IsNotExist(err) {
		t.Fatalf("created directory outside VM root: %v", err)
	}
}
