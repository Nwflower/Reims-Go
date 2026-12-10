package installer

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSecureRemoveProvisionImagePreservesHardLinkAndMarkers(t *testing.T) {
	root := t.TempDir()
	vmDir := filepath.Join(root, "vm")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-secret.bin")
	payload := bytes.Repeat([]byte("EXTERNAL_TARGET_DATA"), 256)
	if err := os.WriteFile(outside, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	imgPath := ProvisionImagePath(vmDir)
	if err := os.Link(outside, imgPath); err != nil {
		t.Fatalf("os.Link: %v", err)
	}
	markers := map[string][]byte{
		provisionStagedMarkerFilename: []byte("staged-sentinel\n"),
		provisionReadyMarkerFilename:  []byte("ready-sentinel\n"),
		provisionWipePendingFilename:  []byte("pending-sentinel\n"),
	}
	for name, data := range markers {
		if err := os.WriteFile(filepath.Join(vmDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := SecureRemoveProvisionImage(vmDir); err == nil {
		t.Fatal("SecureRemoveProvisionImage must refuse hard-linked provisioning image")
	}

	gotOutside, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotOutside, payload) {
		t.Fatal("hard-linked external target file was modified")
	}
	if _, err := os.Lstat(imgPath); err != nil {
		t.Fatalf("hard-linked provisioning entry should remain untouched: %v", err)
	}
	for name, want := range markers {
		got, err := os.ReadFile(filepath.Join(vmDir, name))
		if err != nil {
			t.Fatalf("marker %s missing after refused wipe: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("marker %s changed after refused wipe: got %q, want %q", name, got, want)
		}
	}
}

func TestSecureRemoveProvisionImagePreservesSymlinkAndMarkers(t *testing.T) {
	root := t.TempDir()
	vmDir := filepath.Join(root, "vm")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-symlink-target.bin")
	payload := bytes.Repeat([]byte("SYMLINK_TARGET_DATA"), 256)
	if err := os.WriteFile(outside, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	imgPath := ProvisionImagePath(vmDir)
	if err := os.Symlink(outside, imgPath); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable without Windows privilege: %v", err)
		}
		t.Fatalf("os.Symlink: %v", err)
	}
	markers := map[string][]byte{
		provisionStagedMarkerFilename: []byte("staged-sentinel\n"),
		provisionReadyMarkerFilename:  []byte("ready-sentinel\n"),
		provisionWipePendingFilename:  []byte("pending-sentinel\n"),
	}
	for name, data := range markers {
		if err := os.WriteFile(filepath.Join(vmDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := SecureRemoveProvisionImage(vmDir); err == nil {
		t.Fatal("SecureRemoveProvisionImage must refuse symlinked provisioning image")
	}

	gotOutside, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotOutside, payload) {
		t.Fatal("symlink external target file was modified")
	}
	for name, want := range markers {
		got, err := os.ReadFile(filepath.Join(vmDir, name))
		if err != nil {
			t.Fatalf("marker %s missing after refused wipe: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("marker %s changed after refused wipe: got %q, want %q", name, got, want)
		}
	}
}

func TestSecureRemoveProvisionImageRemovesZeroByteExclusiveFile(t *testing.T) {
	vmDir := t.TempDir()
	imgPath := ProvisionImagePath(vmDir)
	if err := os.WriteFile(imgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeProvisionMarker(vmDir, provisionStagedMarkerFilename)
	writeProvisionMarker(vmDir, provisionReadyMarkerFilename)
	writeProvisionMarker(vmDir, provisionWipePendingFilename)

	if err := SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("SecureRemoveProvisionImage(0-byte exclusive): %v", err)
	}
	if _, err := os.Lstat(imgPath); !os.IsNotExist(err) {
		t.Fatalf("0-byte exclusive provisioning image still exists: %v", err)
	}
	if HasProvisionStagedMarker(vmDir) || HasProvisionReadyMarker(vmDir) || HasProvisionWipePending(vmDir) {
		t.Fatal("expected all markers cleared after removing exclusive 0-byte provisioning image")
	}
}

func TestSecureRemoveProvisionImagePreservesRepublishedImageAndStagedMarker(t *testing.T) {
	vmDir := t.TempDir()
	imgPath := ProvisionImagePath(vmDir)
	if err := os.WriteFile(imgPath, []byte("old-provision-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeProvisionMarker(vmDir, provisionStagedMarkerFilename)
	writeProvisionMarker(vmDir, provisionReadyMarkerFilename)

	republishErr := make(chan error, 1)
	prevHook := beforeFinishProvisionWipe
	t.Cleanup(func() { beforeFinishProvisionWipe = prevHook })
	beforeFinishProvisionWipe = func() {
		_, err := BuildProvisionDiskImage(vmDir, ProvisionConfig{
			AccountName: "reims",
			FullName:    "Reims User",
			Password:    "test-password-123",
			SLAAccepted: true,
		})
		republishErr <- err
	}

	err := SecureRemoveProvisionImage(vmDir)
	if err == nil || !errors.Is(err, errProvisionChanged) {
		t.Fatalf("SecureRemoveProvisionImage with concurrent republish = %v, want %v", err, errProvisionChanged)
	}
	if pubErr := <-republishErr; pubErr != nil {
		t.Fatalf("concurrent BuildProvisionDiskImage failed: %v", pubErr)
	}
	if !HasProvisionImage(vmDir) {
		t.Fatal("newly published provisioning image was removed by stale wipe")
	}
	if !HasProvisionStagedMarker(vmDir) {
		t.Fatal("newly published staged marker was removed by stale wipe")
	}
	if HasProvisionWipePending(vmDir) {
		t.Fatal("unexpected wipe-pending marker after concurrent republish")
	}
}
