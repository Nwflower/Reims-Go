package datamigrate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRelocatePreservesDarwinXattrs(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/install", "image")
	if err := os.Symlink("install", filepath.Join(src, "images/link")); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]string{"images": "directory", "images/install": "file", "images/link": "link"} {
		if err := unix.Lsetxattr(filepath.Join(src, path), "org.reims.test", []byte(value), 0); err != nil {
			t.Fatal(err)
		}
	}
	const quarantine = "0081;62af0000;Safari;50286E88-6BA2-4839-9C72-49711DC2D146"
	path := filepath.Join(src, "images/install")
	if err := unix.Setxattr(path, "com.apple.quarantine", []byte(quarantine), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	switched, err := Relocate(src, dst, func() error { return nil }, nil)
	if err != nil || !switched {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	for _, tc := range []struct{ path, name, value string }{
		{"images", "org.reims.test", "directory"},
		{"images/install", "org.reims.test", "file"},
		{"images/link", "org.reims.test", "link"},
		{"images/install", "com.apple.quarantine", quarantine},
	} {
		value := make([]byte, 256)
		n, err := unix.Lgetxattr(filepath.Join(dst, tc.path), tc.name, value)
		if err != nil || string(value[:n]) != tc.value {
			t.Fatalf("%s on %s: %v, %v", tc.name, tc.path, value, err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source after cleanup: %v", err)
	}
}

func TestRelocateRetainsChangedDarwinXattrs(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/install", "image")
	path := filepath.Join(src, "images/install")
	switched, err := Relocate(src, dst, func() error {
		return unix.Setxattr(path, "org.reims.test", []byte("late edit"), 0)
	}, nil)
	if !switched || err == nil {
		t.Fatalf("relocate with a late edit: %t, %v", switched, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestRelocateProtectsDarwinMetadata(t *testing.T) {
	for _, name := range []string{"resource fork", "ACL"} {
		t.Run(name, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			putMigrationFile(t, src, "images/install", "image")
			path := filepath.Join(src, "images/install")
			if name == "ACL" {
				if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read", path).CombinedOutput(); err != nil {
					t.Skipf("ACL unavailable: %v, %s", err, out)
				}
			} else if err := unix.Setxattr(path, "com.apple.ResourceFork", []byte("keep"), 0); err != nil {
				t.Skipf("resource fork unavailable: %v", err)
			}
			if switched, err := Relocate(src, dst, func() error { return nil }, nil); switched || err == nil {
				t.Fatalf("relocated file with %s: %t, %v", name, switched, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}
