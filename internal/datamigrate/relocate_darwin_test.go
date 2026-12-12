package datamigrate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
	info, err := os.Stat(filepath.Join(dst, "images/install"))
	if err != nil || info.Mode().Perm() != 0o444 {
		t.Fatalf("read-only mode: %v, %v", info, err)
	}
}

func TestDarwinProvenanceOnlyBelongsToSourceSnapshot(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Chmod(0o444); err != nil {
		t.Fatal(err)
	}
	const provenance = "com.apple.provenance"
	before, err := snapshotXattrs(f)
	if err != nil {
		t.Fatal(err)
	}
	// Some hosts don't stamp provenance. Exercise both paths independently
	// of whether this test binary was launched by a quarantined application.
	attrs := map[string]string{provenance: "unrelated source"}
	for _, write := range []bool{true, false} {
		if err := syncFileXattrs(f, attrs, write); err != nil {
			t.Fatal(err)
		}
	}
	after, err := snapshotXattrs(f)
	if err != nil || after[provenance] != before[provenance] {
		t.Fatalf("changed destination provenance: %v", err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if sameMigrationFile(migrationFile{info: info, xattrs: before}, migrationFile{info: info, xattrs: attrs}) {
		t.Fatal("source provenance changes must invalidate the snapshot")
	}
	if err := syncFileXattrs(f, map[string]string{"org.reims.test": "value"}, true); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ordinary xattr write to fail on a read-only file: %v", err)
	}
}

func TestRelocateDarwinMetadataRollback(t *testing.T) {
	for _, side := range []string{"source", "destination"} {
		t.Run(side, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			const rel = "images/安装 包"
			putMigrationFile(t, src, rel, "content")
			original := filepath.Join(src, rel)
			const attr = "org.reims.test"
			if err := unix.Setxattr(original, attr, []byte("before"), 0); err != nil {
				t.Fatal(err)
			}
			var edited bool
			switched, err := Relocate(src, dst, func() error {
				t.Fatal("published changed metadata")
				return nil
			}, func(done, total int64) {
				if edited || done <= total/3 {
					return
				}
				path := original
				if side == "destination" {
					entries, err := os.ReadDir(dst)
					if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".reims-move-") {
						t.Fatalf("missing staging tree: %v", err)
					}
					path = filepath.Join(dst, entries[0].Name(), rel)
				}
				if err := unix.Setxattr(path, attr, []byte("after"), 0); err != nil {
					t.Fatal(err)
				}
				edited = true
			})
			if !edited || switched || err == nil {
				t.Fatalf("edit %t, switch %t, err %v", edited, switched, err)
			}
			if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
				t.Fatalf("staging not rolled back: %v, %v", entries, err)
			}
			if data, err := os.ReadFile(original); err != nil || string(data) != "content" {
				t.Fatalf("source changed: %v", err)
			}
			want := "before"
			if side == "source" {
				want = "after"
			}
			value := make([]byte, 16)
			if n, err := unix.Getxattr(original, attr, value); err != nil || string(value[:n]) != want {
				t.Fatalf("lost source attribute: %v", err)
			}
		})
	}
}

func TestRelocateDarwinSparseDisk(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	const rel = "data/disk"
	putMigrationFile(t, src, rel, "")
	f, err := os.OpenFile(filepath.Join(src, rel), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Exercise both a naturally sparse long gap and small punched holes.
	const size = 64<<20 + 512
	const stride = 1 << 20
	for i := int64(0); i <= 8*stride; i += stride {
		if _, err := f.WriteAt([]byte("disk"), i); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if err := releaseDarwinHole(f, i-stride+4096, stride-4096); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := f.WriteAt([]byte("tail"), size-512); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(src, rel)); err != nil || info.Sys().(*syscall.Stat_t).Blocks*512 > 1<<20 {
		t.Fatalf("fixture lacks sparse extents: %v, %v", info, err)
	}
	if switched, err := Relocate(src, dst, func() error { return nil }, nil); !switched || err != nil {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	info, err := os.Stat(filepath.Join(dst, rel))
	if err != nil || info.Size() != size || info.Sys().(*syscall.Stat_t).Blocks*512 > 1<<20 {
		t.Fatalf("sparse disk expanded: %v, %v", info, err)
	}
}

func TestRelocateRejectsDarwinInheritedACL(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/private", "owner only")
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read,file_inherit,directory_inherit", dst).CombinedOutput(); err != nil {
		t.Fatalf("create destination ACL: %v, %s", err, out)
	}
	switched, err := Relocate(src, dst, func() error {
		t.Fatal("published a file with inherited access")
		return nil
	}, nil)
	if switched || err == nil || !strings.Contains(err.Error(), "access control list") {
		t.Fatalf("expected ACL rejection: %t, %v", switched, err)
	}
	if data, err := os.ReadFile(filepath.Join(src, "images/private")); err != nil || string(data) != "owner only" {
		t.Fatalf("lost source: %v", err)
	}
	if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
		t.Fatalf("staging remained after ACL rejection: %v, %v", entries, err)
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

func TestRelocateRejectsDarwinLinkEscapingThroughParent(t *testing.T) {
	src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
	putMigrationFile(t, outside, "untouched", "external")
	if err := os.Symlink(outside, filepath.Join(src, "external")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("external/untouched", filepath.Join(src, "images")); err != nil {
		t.Fatal(err)
	}
	if switched, err := Relocate(src, dst, func() error { return nil }, nil); switched || err == nil {
		t.Fatalf("accepted external link: %t, %v", switched, err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "untouched")); err != nil || string(data) != "external" {
		t.Fatalf("external target changed: %v", err)
	}
}

func TestRelocateRejectsDarwinImmutableFile(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/install", "protected")
	path := filepath.Join(src, "images/install")
	if err := unix.Chflags(path, unix.UF_IMMUTABLE); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Chflags(path, 0); err != nil {
			t.Error(err)
		}
	}()
	switched, err := Relocate(src, dst, func() error { return nil }, nil)
	if switched || err == nil || !strings.Contains(err.Error(), "file flags") {
		t.Fatalf("lost immutable flag: %t, %v", switched, err)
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
