package datamigrate

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func putMigrationFile(t *testing.T, root, rel, data string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRelocateCleansOnlyMigratedDataAfterSwitch(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	files := []string{"reims-go.json", StampFile, "data/guest/disk", "images/install", "custom/vm/disk", "shared/file"}
	for _, name := range files {
		putMigrationFile(t, src, name, name)
	}
	excluded := []string{"custom/unrelated", "notes.txt", "runtimes/.reims-go-runtime.lock", "runtimes/.reims-go-selection.lock"}
	for _, name := range excluded {
		putMigrationFile(t, src, name, "keep")
	}
	var copied int64
	switched, err := Relocate(src, dst, func() error {
		for _, name := range files {
			for _, dir := range []string{src, dst} {
				if b, err := os.ReadFile(filepath.Join(dir, name)); string(b) != name || err != nil {
					t.Fatalf("file %s under %s: %q, %v", name, dir, b, err)
				}
			}
		}
		return nil
	}, func(done, total int64) {
		if done < copied || done > total {
			t.Fatalf("invalid progress: %d -> %d of %d", copied, done, total)
		}
		copied = done
	}, "custom/vm")
	if !switched || err != nil || copied == 0 {
		t.Fatalf("relocate: %t, %v (copied %d)", switched, err, copied)
	}
	for _, name := range files {
		if _, err := os.Stat(filepath.Join(src, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("source %s remains: %v", name, err)
		}
	}
	for _, name := range excluded {
		if b, err := os.ReadFile(filepath.Join(src, name)); string(b) != "keep" || err != nil {
			t.Fatalf("lost %s: %q, %v", name, b, err)
		}
	}
}

func TestRelocateActivationFailureAllowsRetry(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "data/guest/disk", "original")
	putMigrationFile(t, dst, "runtimes/.reims-go-selection.lock", "existing lock")
	failed := errors.New("location unavailable")
	switched, err := Relocate(src, dst, func() error {
		putMigrationFile(t, dst, "data/guest/boot", "generated")
		putMigrationFile(t, dst, "tmp/work", "temporary")
		return failed
	}, nil)
	if switched || !errors.Is(err, failed) {
		t.Fatalf("failed activation: %t, %v", switched, err)
	}
	if b, err := os.ReadFile(filepath.Join(src, "data/guest/disk")); err != nil || string(b) != "original" {
		t.Fatalf("source disk after rollback: %q, %v", b, err)
	}
	if switched, err := Relocate(src, dst, func() error { return nil }, nil); !switched || err != nil {
		t.Fatalf("retry: %t, %v", switched, err)
	}
}

func TestRelocateChecksSourceBeforeSwitchAndCleanup(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/one", "data")
	switched, err := Relocate(src, dst, func() error {
		t.Fatal("switched from modified source")
		return nil
	}, func(done, total int64) {
		if done > 0 {
			putMigrationFile(t, src, "images/two", "new")
		}
	})
	if switched || err == nil {
		t.Fatalf("source changed before switch: %t, %v", switched, err)
	}
	switched, err = Relocate(src, dst, func() error {
		putMigrationFile(t, src, "images/one", "later edit")
		return nil
	}, nil)
	if !switched || err == nil {
		t.Fatalf("source changed after switch: %t, %v", switched, err)
	}
	if b, err := os.ReadFile(filepath.Join(src, "images/one")); string(b) != "later edit" || err != nil {
		t.Fatalf("lost late edit: %q, %v", b, err)
	}
}

func TestRelocateRejectsNonemptyAndOverlappingDirectories(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	child := filepath.Join(src, "nested")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	putMigrationFile(t, dst, "existing", "keep")
	for _, tc := range []struct {
		source, target string
		want           error
	}{{src, src, ErrOverlappingRoots}, {src, child, ErrOverlappingRoots}, {child, src, ErrOverlappingRoots}, {src, dst, ErrTargetNotEmpty}} {
		switched, err := Relocate(tc.source, tc.target, func() error {
			t.Fatal("activated invalid target")
			return nil
		}, nil)
		if switched || !errors.Is(err, tc.want) {
			t.Errorf("from %s to %s: %t, %v", tc.source, tc.target, switched, err)
		}
	}
}

func TestRelocateRetainsChangedContentWithOldTimestamp(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/one", "first")
	path := filepath.Join(src, "images/one")
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	switched, err := Relocate(src, dst, func() error {
		putMigrationFile(t, src, "images/one", "later")
		return os.Chtimes(path, stat.ModTime(), stat.ModTime())
	}, nil)
	if !switched || err == nil {
		t.Fatalf("source rewritten: %t, %v", switched, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "later" {
		t.Fatalf("lost edited file: %q, %v", b, err)
	}
}

func TestRelocatePreservesLinks(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/iso", "installer")
	if err := os.Link(filepath.Join(src, "images/iso"), filepath.Join(src, "images/hard")); err != nil {
		t.Fatal(err)
	}
	linkErr := os.Symlink("iso", filepath.Join(src, "images/link"))
	switched, err := Relocate(src, dst, func() error { return nil }, nil)
	if !switched || err != nil {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	if linkErr == nil {
		target, err := os.Readlink(filepath.Join(dst, "images/link"))
		if err != nil || target != "iso" {
			t.Fatalf("destination link = %q, %v", target, err)
		}
	} else {
		t.Logf("symbolic link unavailable: %v", linkErr)
	}
	fi, err := os.Stat(filepath.Join(dst, "images/iso"))
	other, otherErr := os.Stat(filepath.Join(dst, "images/hard"))
	if err != nil || otherErr != nil || !os.SameFile(fi, other) {
		t.Fatalf("lost hard link: %v, %v", err, otherErr)
	}
}

func TestRelocateWindowsFolderCasing(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows folder names")
	}
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "Images/installer", "image")
	putMigrationFile(t, src, "RunTimes/.REIMS-GO-RUNTIME.LOCK", "lock")
	putMigrationFile(t, src, "RunTimes/alpha/app.exe", "runtime")
	putMigrationFile(t, dst, "RUNTIMES/.REIMS-GO-SELECTION.LOCK", "existing")
	switched, err := Relocate(src, dst, func() error { return nil }, nil)
	if !switched || err != nil {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	for name, want := range map[string]string{"images/installer": "image", "runtimes/alpha/app.exe": "runtime", "runtimes/.reims-go-selection.lock": "existing"} {
		if data, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(data) != want {
			t.Errorf("target %s = %q, %v", name, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(src, "RunTimes/.REIMS-GO-RUNTIME.LOCK")); err != nil {
		t.Fatal(err)
	}
}

func TestRelocateCopiesMultiKindRuntimeState(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	want := `{"version":1,"active_by_kind":{"reims-vgpu":"intel-a","stambha":"arm-1"},"last_legacy_active":"intel-a"}`
	putMigrationFile(t, src, "reims-go.json", `{"active_runtime":"intel-a"}`)
	putMigrationFile(t, src, "runtimes-state.json", want)
	switched, err := Relocate(src, dst, func() error { return nil }, nil)
	if !switched || err != nil {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "runtimes-state.json"))
	if err != nil {
		t.Fatalf("read migrated runtimes-state.json: %v", err)
	}
	if string(got) != want {
		t.Fatalf("migrated runtimes-state.json = %q, want %q", string(got), want)
	}
}
