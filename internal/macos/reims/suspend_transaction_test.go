package reims

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestVMOperationLockExcludesAnotherHandle(t *testing.T) {
	dir := t.TempDir()
	release, err := LockVMOperation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = LockVMOperation(dir); !errors.Is(err, ErrVMOperationBusy) {
		t.Fatalf("second lock = %v, want busy", err)
	}
	release()
	release, err = LockVMOperation(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestSuspendTransactionRejectsChangedBackingFile(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "disk.qcow2")
	base := filepath.Join(dir, "base.qcow2")
	for _, path := range []string{top, base, filepath.Join(dir, "vm.toml"), SuspendStatePath(dir) + ".tmp"} {
		if err := os.WriteFile(path, []byte("test data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := VMDetail{Name: "test", Directory: dir, CPUs: 2, Memory: "4G"}
	runtime := rt.Installed{Commit: "test"}
	if _, err := SealSuspend(d, runtime, []string{top, base}); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateSuspendFiles(d, runtime); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(base, base+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, []byte("test data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(base, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateSuspendFiles(d, runtime); err == nil || !strings.Contains(err.Error(), "base.qcow2") {
		t.Fatalf("replaced backing file not detected: %v", err)
	}
}

func TestSuspendTransactionKeepsSealedFilesWhenPublicationFails(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "OVMF_VARS.fd")
	stagedState := SuspendStatePath(dir) + ".tmp"
	for _, path := range []string{media, filepath.Join(dir, "vm.toml"), stagedState} {
		if err := os.WriteFile(path, []byte("test state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(SuspendMetaPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	d := VMDetail{Name: "test", Directory: dir}
	runtime := rt.Installed{Commit: "test"}
	if _, err := SealSuspend(d, runtime, []string{media}); err == nil {
		t.Fatal("expected publication to fail")
	}
	if !HasSuspendState(dir) {
		t.Fatal("published state and staged metadata should be recoverable")
	}
	files, err := ValidateSuspendFiles(d, runtime)
	if err != nil || files.State != SuspendStatePath(dir) || len(files.Paths) != 1 || files.Paths[0] != media {
		t.Fatalf("recoverable snapshot = %q, %v, %v", files.State, files.Paths, err)
	}
}

func TestSuspendTransactionChecksRuntimeCompatibilityFamily(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "disk.qcow2")
	for _, path := range []string{media, filepath.Join(dir, "vm.toml"), SuspendStatePath(dir) + ".tmp"} {
		if err := os.WriteFile(path, []byte("test state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := VMDetail{Name: "test", Directory: dir, CPUs: 2}
	saved := rt.Installed{Commit: "a1b2c3d-p1", Manifest: rt.Manifest{
		SuspendCompatID: "a1b2c3d", VendorQemuCommit: strings.Repeat("a", 40),
	}}
	if _, err := SealSuspend(d, saved, []string{media}); err != nil {
		t.Fatal(err)
	}
	info, err := ReadSuspendInfo(dir)
	if err != nil || info.SuspendCompatID != "a1b2c3d" {
		t.Fatalf("saved suspend compatibility = %+v, %v", info, err)
	}
	candidate := rt.Installed{Commit: "a1b2c3d-p2", Manifest: rt.Manifest{
		SuspendCompatID: "a1b2c3d", VendorQemuCommit: strings.Repeat("b", 40),
	}}
	if _, err := ValidateSuspendFiles(d, candidate); err != nil {
		t.Fatalf("compatible revision rejected: %v", err)
	}

	otherFamily := candidate
	otherFamily.Commit = "d4e5f6a"
	otherFamily.Manifest.SuspendCompatID = "d4e5f6a"
	if _, err := ValidateSuspendFiles(d, otherFamily); err == nil || !strings.Contains(err.Error(), "Suspend compatibility") {
		t.Fatalf("different family was not rejected: %v", err)
	}
	if !HasSuspendState(dir) {
		t.Fatal("compatibility check removed the saved state")
	}

	if err := os.WriteFile(media, []byte("changed disk content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateSuspendFiles(d, candidate); err == nil || !strings.Contains(err.Error(), "disk.qcow2") {
		t.Fatalf("compatible revision bypassed media verification: %v", err)
	}
}
