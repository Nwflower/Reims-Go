package datamigrate

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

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
