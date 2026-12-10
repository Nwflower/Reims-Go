package reims

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func TestKeepFilesIgnoresLockedProvisionInSharedDirectory(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vm")
	disk := filepath.Join(vmDir, "disk.qcow2")
	target := testDiskVM(t, "target", vmDir, disk)
	other := driver.VMInfo{Name: "other", Directory: vmDir}
	writeTestRegistrations(t, c, target, other)
	payload := []byte("shared provision")
	path, markers := writeTestProvisionWithMarkers(t, vmDir, payload)
	release, err := c.LockCoWDisks(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = c.deleteKeepFiles(ctx, target.Name, func() error {
		writeTestRegistrations(t, c, other)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil || len(vms) != 1 || vms[0].Name != other.Name {
		t.Fatalf("registry after keep-files = %+v, %v", vms, err)
	}
	assertProvisionAndMarkersUnchanged(t, vmDir, payload, markers)
}

func TestFullDeleteRejectsChangedDiskIdentities(t *testing.T) {
	for _, change := range []string{"replacement", "missing", "swapped"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
			vmDir := filepath.Join(root, "vm")
			disk := filepath.Join(vmDir, "disk.qcow2")
			vm := testDiskVM(t, "target", vmDir, disk)
			diskData := []byte("system disk")
			provisionData := []byte("provision image")
			writeTestCoWFile(t, disk, diskData)
			image, markers := writeTestProvisionWithMarkers(t, vmDir, provisionData)
			writeTestRegistrations(t, c, vm)
			parked := filepath.Join(root, "parked.img")
			replacement := filepath.Join(root, "replacement.img")
			replacementData := []byte("replacement provision image")
			writeTestCoWFile(t, replacement, replacementData)

			unlockRegistry, err := c.lockDeleteRegistry(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { unlockRegistry() }()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			removeCalled := errors.New("remove callback called after replacement")
			go func() {
				done <- c.deleteFull(ctx, vm.Name, nil, func() error { return removeCalled })
			}()
			for {
				select {
				case err := <-done:
					t.Fatalf("delete finished before the disk identity changed: %v", err)
				case <-ctx.Done():
					t.Fatal("delete did not acquire the provisioning disk lock")
				default:
				}
				probe, stop := context.WithTimeout(ctx, 20*time.Millisecond)
				release, err := c.LockCoWDisks(probe, image)
				stop()
				if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				release()
				time.Sleep(10 * time.Millisecond)
			}
			if err := os.Rename(image, parked); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "replacement":
				if err := os.Rename(replacement, image); err != nil {
					t.Fatal(err)
				}
				provisionData = replacementData
			case "swapped":
				if err := os.Rename(disk, image); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(parked, disk); err != nil {
					t.Fatal(err)
				}
				diskData, provisionData = provisionData, diskData
			}
			unlockRegistry()
			unlockRegistry = func() {}
			if err := <-done; err == nil || !strings.Contains(err.Error(), "disk identity changed") {
				t.Fatalf("full delete after %s = %v", change, err)
			}
			if got, err := os.ReadFile(disk); err != nil || string(got) != string(diskData) {
				t.Fatalf("system disk = %q, %v", got, err)
			}
			if change == "missing" {
				if _, err := os.Stat(image); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("old provisioning path = %v, want absent", err)
				}
				if got, err := os.ReadFile(parked); err != nil || string(got) != string(provisionData) {
					t.Fatalf("parked image = %q, %v", got, err)
				}
			} else {
				assertProvisionAndMarkersUnchanged(t, vmDir, provisionData, markers)
			}
		})
	}
}

func TestKeepFilesRefusesProvisionChangesAfterUnregister(t *testing.T) {
	for _, change := range []string{"image", "directory", "new_image"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
			vmDir := filepath.Join(root, "vm")
			vm := testDiskVM(t, "target", vmDir, filepath.Join(vmDir, "disk.qcow2"))
			writeTestRegistrations(t, c, vm)
			original := []byte("original provision")
			image, markers := writeTestProvisionWithMarkers(t, vmDir, original)
			saved := filepath.Join(root, "saved")
			if change == "new_image" {
				if err := os.Remove(image); err != nil {
					t.Fatal(err)
				}
			}
			replacement := []byte("replacement provision")
			err := c.deleteKeepFiles(context.Background(), vm.Name, func() error {
				writeTestRegistrations(t, c)
				switch change {
				case "image":
					if err := os.Rename(image, saved); err != nil {
						return err
					}
				case "directory":
					if err := os.Rename(vmDir, saved); err != nil {
						return err
					}
				}
				_, markers = writeTestProvisionWithMarkers(t, vmDir, replacement)
				return nil
			})
			var cleanup *DeleteCleanupError
			if !errors.As(err, &cleanup) || !strings.Contains(err.Error(), "identity changed") {
				t.Fatalf("keep-files after %s change = %v", change, err)
			}
			assertProvisionAndMarkersUnchanged(t, vmDir, replacement, markers)
			if change == "directory" {
				saved = installer.ProvisionImagePath(saved)
			}
			if change != "new_image" {
				if got, err := os.ReadFile(saved); err != nil || string(got) != string(original) {
					t.Fatalf("original image = %q, %v", got, err)
				}
			}
		})
	}
}
