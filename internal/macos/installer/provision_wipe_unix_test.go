//go:build !windows

package installer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStagedProvisionWipePreservesRepublishedImage(t *testing.T) {
	t.Run("finish after wipe", func(t *testing.T) { testStagedProvisionWipe(t, false) })
	t.Run("restore name occupied", func(t *testing.T) { testStagedProvisionWipe(t, true) })
}

func testStagedProvisionWipe(t *testing.T, recoverFailedWipe bool) {
	t.Helper()
	dir := t.TempDir()
	dirfd, err := openProvisionDirFD(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dirfd)
	path := ProvisionImagePath(dir)
	markers := []string{provisionStagedMarkerFilename, provisionReadyMarkerFilename, provisionWipePendingFilename}
	old := []byte("old provisioning image")
	if err := os.WriteFile(path, old, 0o400); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(held.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(dir, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedFD, err := openProvisionDirFD(stage, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stagedFD)
	if err := unix.Renameat(dirfd, ProvisionImageFilename, stagedFD, ProvisionImageFilename); err != nil {
		t.Fatal(err)
	}

	replacement := []byte("republished provisioning image")
	if err := os.WriteFile(path, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, marker := range markers {
		if err := os.WriteFile(filepath.Join(dir, marker), []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if recoverFailedWipe {
		err := restoreStagedUnixProvisionImage(dirfd, stagedFD, ProvisionImagePath(stage), path, unixFileState(st), unix.EIO)
		if !errors.Is(err, unix.EIO) || !errors.Is(err, unix.EEXIST) {
			t.Fatalf("restore after republication = %v, want original wipe and link errors", err)
		}
	} else {
		if err := wipeStagedUnixProvisionImage(stagedFD, path, unixFileState(st)); err != nil {
			t.Fatal(err)
		}
		if _, err := finishUnixProvisionWipe(dirfd, path); !errors.Is(err, errProvisionChanged) {
			t.Fatalf("finish after republication = %v", err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(replacement) {
		t.Fatalf("republished image = %q, %v", got, err)
	}
	for _, marker := range markers {
		if got, err := os.ReadFile(filepath.Join(dir, marker)); err != nil || string(got) != marker {
			t.Fatalf("republished marker %s = %q, %v", marker, got, err)
		}
	}
	if _, err := os.Stat(ProvisionImagePath(stage)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged image still present: %v", err)
	}
	wiped := make([]byte, len(old))
	if _, err := held.ReadAt(wiped, 0); err != nil || string(wiped) != string(make([]byte, len(old))) {
		t.Fatalf("old image was not zero-filled: %q, %v", wiped, err)
	}
}

func TestRestoreStagedUnixProvisionImageReportsRetainedPath(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "stage")
	stagedPath := ProvisionImagePath(stage)
	if err := os.MkdirAll(stagedPath, 0o700); err != nil {
		t.Fatal(err)
	}
	dirfd, err := openProvisionDirFD(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dirfd)
	stagedFD, err := openProvisionDirFD(stage, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stagedFD)

	err = restoreStagedUnixProvisionImage(dirfd, stagedFD, stagedPath, ProvisionImagePath(dir), ProvisionFileState{}, unix.EIO)
	if !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), "remove private provisioning image "+stagedPath) {
		t.Fatalf("recovery error = %v, want cleanup failure with retained path %s", err, stagedPath)
	}
}

func TestProvisionWipeFollowsVMDirectorySymlinkOnUnix(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real-vm")
	link := filepath.Join(root, "linked-vm")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ProvisionImagePath(realDir), []byte("provision image"), 0o600); err != nil {
		t.Fatal(err)
	}
	WriteProvisionReadyMarker(link)
	if !HasProvisionImage(link) || !HasProvisionReadyMarker(link) {
		t.Fatal("image and ready marker must be visible through the VM directory symlink")
	}
	if err := SecureRemoveProvisionImage(link); err != nil {
		t.Fatal(err)
	}
	if HasProvisionImage(realDir) || HasProvisionReadyMarker(realDir) {
		t.Fatal("image or ready marker remains in the real VM directory")
	}

	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("outside marker target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(realDir, provisionReadyMarkerFilename)); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(realDir, provisionStagedMarkerFilename)); err != nil {
		t.Fatal(err)
	}
	if HasProvisionReadyMarker(link) || HasProvisionStagedMarker(link) {
		t.Fatal("linked markers must be rejected inside a symlinked VM directory")
	}
	if err := SecureRemoveProvisionImage(link); err == nil {
		t.Fatal("wipe accepted linked markers")
	}
	for _, marker := range []string{provisionReadyMarkerFilename, provisionStagedMarkerFilename} {
		if _, err := os.Lstat(filepath.Join(realDir, marker)); err != nil {
			t.Fatalf("refused marker %s was removed: %v", marker, err)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside marker target" {
		t.Fatalf("outside marker target = %q, %v", got, err)
	}
}

func TestClearUnixReadOnlyRejectsFIFOWithoutWriter(t *testing.T) {
	dir := t.TempDir()
	path := ProvisionImagePath(dir)
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	dirfd, err := openProvisionDirFD(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dirfd)
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, ProvisionImageFilename, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- clearUnixReadOnlyIfExclusive(dirfd, ProvisionImageFilename, path, unixFileState(st))
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errProvisionUnsafeFile) {
			t.Fatalf("read-only FIFO = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("read-only fallback blocked on a FIFO without a writer")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("FIFO mode changed: %v, %v", info, err)
	}
}
