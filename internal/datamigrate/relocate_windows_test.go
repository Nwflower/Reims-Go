package datamigrate

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMigrationSparseProbeReportsUnsupportedDevice(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := markMigrationFileSparse(writer); !errors.Is(err, ErrSparseUnsupported) {
		t.Fatalf("sparse probe: %v", err)
	}
}

func TestRelocateNTFSStreamsAndSparseDisks(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/disk", "")
	disk := filepath.Join(src, "images/disk")
	f, err := os.OpenFile(disk, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var returned uint32
	if err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil); err != nil {
		t.Skipf("sparse files unavailable: %v", err)
	}
	const size = 8 << 20
	if _, err := f.WriteAt([]byte("disk"), size-4); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disk+":Zone.Identifier", []byte("zone"), 0o600); err != nil {
		t.Skipf("named streams unavailable: %v", err)
	}
	if switched, err := Relocate(src, dst, func() error { return nil }, nil); !switched || err != nil {
		t.Fatalf("relocate: %t, %v", switched, err)
	}
	newDisk := filepath.Join(dst, "images/disk")
	if b, err := os.ReadFile(newDisk + ":Zone.Identifier"); err != nil || string(b) != "zone" {
		t.Fatalf("named stream: %q, %v", b, err)
	}
	st, err := os.Stat(newDisk)
	if err != nil || st.Size() != size || st.Sys().(*syscall.Win32FileAttributeData).FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE == 0 {
		t.Fatalf("sparse disk: %v, %v", st, err)
	}
}

func TestRelocateWindowsFolderCasing(t *testing.T) {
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

func TestRelocateProtectsDirectoryStreams(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putMigrationFile(t, src, "images/iso", "image")
	stream := filepath.Join(src, "images") + ":notes"
	if err := os.WriteFile(stream, []byte("keep"), 0o600); err != nil {
		t.Skipf("directory streams unavailable: %v", err)
	}
	if switched, err := Relocate(src, dst, func() error { return nil }, nil); switched || err == nil {
		t.Fatalf("relocated a directory with a named stream: %t, %v", switched, err)
	}
	if b, err := os.ReadFile(stream); err != nil || string(b) != "keep" {
		t.Fatalf("lost directory stream: %q, %v", b, err)
	}
}
