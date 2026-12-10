package reims

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func TestKeepFilesRejectsProvisionReplacedWhileWaitingForLock(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vm")
	vm := testDiskVM(t, "target", vmDir, filepath.Join(vmDir, "disk.qcow2"))
	writeTestRegistrations(t, c, vm)
	original := []byte("original provision")
	image, markers := writeTestProvisionWithMarkers(t, vmDir, original)
	parked := filepath.Join(root, "parked.img")
	replacement := filepath.Join(root, "replacement.img")
	replacementData := []byte("replacement provision")
	writeTestCoWFile(t, replacement, replacementData)

	releaseDisk, err := c.LockCoWDisks(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { releaseDisk() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	removeCalled := false
	go func() {
		done <- c.deleteKeepFiles(ctx, vm.Name, func() error {
			removeCalled = true
			return errors.New("remove callback called after replacement")
		})
	}()

	// Wait until deleteKeepFiles finishes its initial registry check and is blocked
	// on the disk lock, then hold the registry lock while handing over the disk lock.
	time.Sleep(50 * time.Millisecond)
	unlockRegistry, err := c.lockDeleteRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unlockRegistry() }()
	releaseDisk()
	releaseDisk = func() {}

	for {
		select {
		case err := <-done:
			t.Fatalf("keep-files finished before replacement: %v", err)
		case <-ctx.Done():
			t.Fatal("keep-files did not acquire the provisioning disk lock")
		default:
		}
		probe, stop := context.WithTimeout(ctx, 20*time.Millisecond)
		probeRelease, err := c.LockCoWDisks(probe, image)
		stop()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		probeRelease()
		time.Sleep(10 * time.Millisecond)
	}

	if err := os.Rename(image, parked); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, image); err != nil {
		t.Fatal(err)
	}
	unlockRegistry()
	unlockRegistry = func() {}

	if err := <-done; err == nil || !strings.Contains(err.Error(), "provisioning media changed") {
		t.Fatalf("keep-files after replacement = %v, want provisioning media changed error", err)
	}
	if removeCalled {
		t.Fatal("removeVM callback should not run when provisioning identity changed before unregister")
	}
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil || len(vms) != 1 || vms[0].Name != vm.Name {
		t.Fatalf("registry after rejected keep-files = %+v, %v", vms, err)
	}
	assertProvisionAndMarkersUnchanged(t, vmDir, replacementData, markers)
}

func TestDeletePreservesWindowsRootRelativeAndJunctionDotDotPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific reims-ctl path semantics")
	}
	for _, mode := range []string{"root_relative", "junction_dotdot"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
			poolDir := filepath.Join(root, "pool")
			targetDir := filepath.Join(poolDir, "target")
			otherDir := filepath.Join(poolDir, "other")
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(otherDir, 0o755); err != nil {
				t.Fatal(err)
			}
			targetDisk := filepath.Join(targetDir, "disk.qcow2")
			writeTestCoWFile(t, targetDisk, []byte("target disk"))
			target := testDiskVM(t, "target", targetDir, targetDisk)
			payload := []byte("shared provision")
			_, markers := writeTestProvisionWithMarkers(t, targetDir, payload)

			var otherInstaller string
			if mode == "root_relative" {
				vol := filepath.VolumeName(targetDir)
				otherInstaller = filepath.Join(strings.TrimPrefix(targetDir, vol), "missing.iso")
			} else {
				elsewhere := filepath.Join(root, "elsewhere", "sub")
				if err := os.MkdirAll(elsewhere, 0o755); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(poolDir, "link")
				if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, elsewhere).CombinedOutput(); err != nil {
					t.Fatalf("create junction: %v (%s)", err, out)
				}
				otherInstaller = `..\link\..\target\missing.iso`
			}
			other := driver.VMInfo{Name: "other", Directory: otherDir}
			tomlBody := "disk = " + `"` + strings.ReplaceAll(filepath.Join(otherDir, "other.qcow2"), `\`, `\\`) + `"` + "\n" +
				"[q35]\ninstaller = " + `"` + strings.ReplaceAll(otherInstaller, `\`, `\\`) + `"` + "\n"
			if err := os.WriteFile(filepath.Join(otherDir, "vm.toml"), []byte(tomlBody), 0o600); err != nil {
				t.Fatal(err)
			}
			writeTestRegistrations(t, c, target, other)

			removeCalled := false
			err := c.deleteFull(context.Background(), target.Name, nil, func() error {
				removeCalled = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "another registered VM") {
				t.Fatalf("deleteFull with %s = %v, want shared directory refusal", mode, err)
			}
			if removeCalled {
				t.Fatalf("deleteFull invoked removeVM for %s", mode)
			}
			assertProvisionAndMarkersUnchanged(t, targetDir, payload, markers)

			err = c.deleteKeepFiles(context.Background(), target.Name, func() error {
				writeTestRegistrations(t, c, other)
				return nil
			})
			if err != nil {
				t.Fatalf("deleteKeepFiles with %s = %v", mode, err)
			}
			assertProvisionAndMarkersUnchanged(t, targetDir, payload, markers)
		})
	}
}
