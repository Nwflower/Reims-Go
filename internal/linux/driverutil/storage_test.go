package driverutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestDeleteVMRechecksOwnerAfterStop(t *testing.T) {
	root := t.TempDir()
	const subdir = "vms/test"
	vmDir := filepath.Join(root, subdir, "guest")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "test.driver"
	if err := driver.WriteOwnerDriver(vmDir, id); err != nil {
		t.Fatal(err)
	}
	owned := func(path string) bool { return Owned(path, func() string { return id }) }
	err := DeleteVM(root, subdir, vmDir, "config.json", owned, false, func() error {
		if err := driver.WriteOwnerDriver(vmDir, "other.driver"); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if err == nil || driver.ReadOwnerDriver(vmDir) != "other.driver" {
		t.Fatalf("owner change during stop: %v", err)
	}
}

func TestFindVMExactBeforeFolded(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(_ string, base string) (string, error) {
		if base == "a" {
			return "Guest", nil
		}
		return "guest", nil
	}
	got, dir, err := FindVM(root, func(string) bool { return true }, "guest", "test", read, func(s string) string { return s })
	if err != nil || got != "guest" || filepath.Base(dir) != "b" {
		t.Fatalf("lookup: %q %q %v", got, dir, err)
	}
}
