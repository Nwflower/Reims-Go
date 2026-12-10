//go:build !windows

package installer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStagedProvisionWipePreservesRepublishedImage(t *testing.T) {
	dir := t.TempDir()
	dirfd, err := openProvisionDirFD(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dirfd)
	path := ProvisionImagePath(dir)
	marker := filepath.Join(dir, provisionStagedMarkerFilename)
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
	if err := os.WriteFile(marker, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wipeStagedUnixProvisionImage(stagedFD, path, unixFileState(st)); err != nil {
		t.Fatal(err)
	}
	if err := finishUnixProvisionWipe(dirfd, path); !errors.Is(err, errProvisionChanged) {
		t.Fatalf("finish after republication = %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(replacement) {
		t.Fatalf("republished image = %q, %v", got, err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "1\n" {
		t.Fatalf("republished marker = %q, %v", got, err)
	}
	if _, err := os.Stat(ProvisionImagePath(stage)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged image still present: %v", err)
	}
	wiped := make([]byte, len(old))
	if _, err := held.ReadAt(wiped, 0); err != nil || string(wiped) != string(make([]byte, len(old))) {
		t.Fatalf("old image was not zero-filled: %q, %v", wiped, err)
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
