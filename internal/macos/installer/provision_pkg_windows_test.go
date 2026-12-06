//go:build windows

package installer

import (
	"bytes"
	"os"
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
