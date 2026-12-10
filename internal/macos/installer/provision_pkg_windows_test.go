//go:build windows

package installer

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSecureRemoveProvisionImageMarksWipePendingWhenLockedOnWindows(t *testing.T) {
	vmDir := t.TempDir()
	imgPath := ProvisionImagePath(vmDir)
	payload := bytes.Repeat([]byte("SECRET_HASH_BYTES"), 128)
	if err := os.WriteFile(imgPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Open with FILE_SHARE_READ | FILE_SHARE_DELETE (no FILE_SHARE_WRITE),
	// mirroring a reader holding the image open while disallowing O_WRONLY wipe.
	ptr, err := windows.UTF16PtrFromString(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	removeErr := SecureRemoveProvisionImage(vmDir)
	_ = windows.CloseHandle(h)

	if removeErr == nil {
		t.Fatal("SecureRemoveProvisionImage must fail when O_WRONLY wipe is blocked instead of unlinking unwiped secret data")
	}
	if !HasProvisionWipePending(vmDir) {
		t.Fatal("expected wipe-pending marker to be written when secure wipe fails")
	}
	if !HasProvisionImage(vmDir) {
		t.Fatal("unwiped provisioning image must NOT be unlinked when overwrite fails")
	}

	// Once handle is closed, retrying SecureRemoveProvisionImage succeeds and clears wipe-pending.
	if err := SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("retry SecureRemoveProvisionImage after unlock failed: %v", err)
	}
	if HasProvisionImage(vmDir) || HasProvisionWipePending(vmDir) {
		t.Fatal("expected image and wipe-pending marker cleared after retry")
	}
}

func TestSecureRemoveProvisionImageDoesNotOverwriteLinkedPendingMarkerOnWindows(t *testing.T) {
	root := t.TempDir()
	vmDir := filepath.Join(root, "vm")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgPath := ProvisionImagePath(vmDir)
	payload := bytes.Repeat([]byte("LOCKED_SECRET"), 128)
	if err := os.WriteFile(imgPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	outsideMarker := filepath.Join(root, "outside-marker.txt")
	const wantOutside = "DO_NOT_TRUNCATE_OUTSIDE_MARKER\n"
	if err := os.WriteFile(outsideMarker, []byte(wantOutside), 0o600); err != nil {
		t.Fatal(err)
	}
	pendingPath := filepath.Join(vmDir, provisionWipePendingFilename)
	if err := os.Link(outsideMarker, pendingPath); err != nil {
		t.Fatalf("os.Link pending marker: %v", err)
	}

	ptr, err := windows.UTF16PtrFromString(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	removeErr := SecureRemoveProvisionImage(vmDir)
	_ = windows.CloseHandle(h)

	if removeErr == nil {
		t.Fatal("expected SecureRemoveProvisionImage to fail while locked")
	}
	got, err := os.ReadFile(outsideMarker)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantOutside {
		t.Fatalf("hard-linked pending marker modified outside file: got %q, want %q", got, wantOutside)
	}
}

func TestSecureRemoveProvisionImageRejectsJunctionDirOnWindows(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real-vm")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgPath := ProvisionImagePath(realDir)
	payload := bytes.Repeat([]byte("JUNCTION_TARGET_SECRET"), 128)
	if err := os.WriteFile(imgPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	stagedPath := filepath.Join(realDir, provisionStagedMarkerFilename)
	const wantStaged = "real-staged\n"
	if err := os.WriteFile(stagedPath, []byte(wantStaged), 0o600); err != nil {
		t.Fatal(err)
	}

	junctionDir := filepath.Join(root, "junction-vm")
	out, err := exec.Command("cmd", "/c", "mklink", "/J", junctionDir, realDir).CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, out)
	}

	if err := SecureRemoveProvisionImage(junctionDir); err == nil {
		t.Fatal("SecureRemoveProvisionImage must reject a directory junction")
	}
	gotImg, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotImg, payload) {
		t.Fatal("junction target provisioning image was modified")
	}
	gotStaged, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotStaged) != wantStaged {
		t.Fatalf("junction target staged marker changed: got %q, want %q", gotStaged, wantStaged)
	}
}

func TestProvisionWipePinsVerifiedDirectoryOnWindows(t *testing.T) {
	vmDir := filepath.Join(t.TempDir(), "vm")
	if err := os.Mkdir(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	moved := vmDir + "-moved"
	renameErr := os.Rename(vmDir, moved)
	windows.CloseHandle(dir)
	if renameErr == nil {
		t.Fatal("renamed a directory while its verified handle was pinned")
	}
	if err := os.Rename(vmDir, moved); err != nil {
		t.Fatalf("rename after releasing the verified handle: %v", err)
	}
}

func TestWindowsReadonlyWipeChecksExpectedFileBeforeClearingAttribute(t *testing.T) {
	vmDir := t.TempDir()
	path := ProvisionImagePath(vmDir)
	const payload = "readonly provision image"
	if err := os.WriteFile(path, []byte(payload), 0o400); err != nil {
		t.Fatal(err)
	}
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	h, err := openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ, windows.FILE_OPEN)
	if err != nil {
		windows.CloseHandle(dir)
		t.Fatal(err)
	}
	info, err := verifyExclusiveDiskFileHandle(h, path, nil)
	windows.CloseHandle(h)
	if err != nil {
		windows.CloseHandle(dir)
		t.Fatal(err)
	}
	expected := winFileState(info)
	expected.File ^= 1
	clearErr := clearWinReadOnlyIfExclusive(dir, path, expected)
	windows.CloseHandle(dir)
	if !errors.Is(clearErr, errProvisionChanged) {
		t.Fatalf("clear read-only with mismatched identity = %v", clearErr)
	}
	if current, err := os.Stat(path); err != nil || current.Mode().Perm()&0o200 != 0 {
		t.Fatalf("read-only attribute changed: %v, %v", current, err)
	}
	if err := SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("wipe verified read-only file: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisioning image still present: %v", err)
	}
}
