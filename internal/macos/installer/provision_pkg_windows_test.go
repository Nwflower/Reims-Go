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

func TestProvisionWipeFollowsVMDirectoryJunctionOnWindows(t *testing.T) {
	root := t.TempDir()
	storageDir := filepath.Join(root, "storage")
	realDir := filepath.Join(storageDir, "real-vm")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	junctionDir := filepath.Join(root, "junction-vm")
	makeProvisionJunction(t, junctionDir, realDir)
	if _, err := BuildProvisionDiskImage(junctionDir, ProvisionConfig{
		AccountName: "reims",
		FullName:    "Reims User",
		Password:    "test-password-123",
		SLAAccepted: true,
	}); err != nil {
		t.Fatal(err)
	}
	WriteProvisionReadyMarker(junctionDir)
	if err := writeSafeProvisionMarker(junctionDir, provisionWipePendingFilename); err != nil {
		t.Fatal(err)
	}
	if !HasProvisionImage(junctionDir) || !HasProvisionStagedMarker(junctionDir) ||
		!HasProvisionReadyMarker(junctionDir) || !HasProvisionWipePending(junctionDir) {
		t.Fatal("provisioning image and markers must be visible through the VM directory junction")
	}
	storageLink := filepath.Join(root, "linked-storage")
	makeProvisionJunction(t, storageLink, storageDir)
	nestedDir := filepath.Join(storageLink, "real-vm")
	if !HasProvisionImage(nestedDir) || !HasProvisionReadyMarker(nestedDir) {
		t.Fatal("provisioning image and ready marker must be visible through a junction in a parent path")
	}
	if err := SecureRemoveProvisionImage(nestedDir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ProvisionImageFilename, provisionStagedMarkerFilename, provisionReadyMarkerFilename, provisionWipePendingFilename} {
		if _, err := os.Lstat(filepath.Join(realDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still present in junction target after wipe: %v", name, err)
		}
	}
	if _, err := os.Stat(junctionDir); err != nil {
		t.Fatalf("junction was damaged: %v", err)
	}
}

func TestProvisionWipeRejectsLinksInsideVMDirectoryJunctionOnWindows(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real-vm")
	outsideDir := filepath.Join(root, "outside")
	for _, dir := range []string{realDir, outsideDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	junctionDir := filepath.Join(root, "junction-vm")
	makeProvisionJunction(t, junctionDir, realDir)
	const payload = "outside target"
	outside := filepath.Join(outsideDir, "sentinel")
	if err := os.WriteFile(outside, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	image := ProvisionImagePath(realDir)
	if err := os.Link(outside, image); err != nil {
		t.Fatal(err)
	}
	if HasProvisionImage(junctionDir) {
		t.Fatal("hard-linked image reported as present")
	}
	if err := SecureRemoveProvisionImage(junctionDir); !errors.Is(err, errProvisionUnsafeFile) {
		t.Fatalf("wipe with hard-linked image = %v", err)
	}
	if _, err := os.Lstat(image); err != nil {
		t.Fatalf("refused image was removed: %v", err)
	}
	if err := os.Remove(image); err != nil {
		t.Fatal(err)
	}

	stagedPath := filepath.Join(realDir, provisionStagedMarkerFilename)
	readyPath := filepath.Join(realDir, provisionReadyMarkerFilename)
	if err := os.Link(outside, stagedPath); err != nil {
		t.Fatal(err)
	}
	makeProvisionJunction(t, readyPath, outsideDir)
	if HasProvisionStagedMarker(junctionDir) || HasProvisionReadyMarker(junctionDir) {
		t.Fatal("linked markers reported as present")
	}
	for _, marker := range []string{provisionStagedMarkerFilename, provisionReadyMarkerFilename} {
		if err := writeSafeProvisionMarker(junctionDir, marker); !errors.Is(err, errProvisionUnsafeFile) {
			t.Fatalf("write linked marker %s = %v", marker, err)
		}
	}
	if err := SecureRemoveProvisionImage(junctionDir); !errors.Is(err, errProvisionUnsafeFile) {
		t.Fatalf("wipe with linked markers = %v", err)
	}
	for _, marker := range []string{stagedPath, readyPath} {
		if _, err := os.Lstat(marker); err != nil {
			t.Fatalf("refused marker %s was removed: %v", marker, err)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != payload {
		t.Fatalf("outside target = %q, %v", got, err)
	}
}

func TestCheckedProvisionWipeRejectsChangedVMDirectoryJunctionOnWindows(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "old-vm")
	newDir := filepath.Join(root, "new-vm")
	const payload = "provisioning image"
	for _, dir := range []string{oldDir, newDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ProvisionImagePath(dir), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	junctionDir := filepath.Join(root, "junction-vm")
	makeProvisionJunction(t, junctionDir, oldDir)
	dir, err := openProvisionDir(junctionDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var directoryInfo windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(dir, &directoryInfo)
	windows.CloseHandle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(junctionDir); err != nil {
		t.Fatal(err)
	}
	makeProvisionJunction(t, junctionDir, newDir)
	if err := SecureRemoveCheckedProvisionImage(junctionDir, winFileState(directoryInfo), ProvisionFileState{}); !errors.Is(err, errProvisionChanged) ||
		err.Error() != errProvisionChanged.Error()+": "+junctionDir {
		t.Fatalf("wipe after changing junction target = %v, want directory identity error", err)
	}
	for _, dir := range []string{oldDir, newDir} {
		if got, err := os.ReadFile(ProvisionImagePath(dir)); err != nil || string(got) != payload {
			t.Fatalf("image in %s = %q, %v", dir, got, err)
		}
	}
}

func makeProvisionJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, out)
	}
}

func TestProvisionWipePinsVerifiedDirectoryOnWindows(t *testing.T) {
	root := t.TempDir()
	vmDir := filepath.Join(root, "vm")
	if err := os.Mkdir(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	junctionDir := filepath.Join(root, "junction-vm")
	makeProvisionJunction(t, junctionDir, vmDir)
	dir, err := openProvisionDir(junctionDir, nil)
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
