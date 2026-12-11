package reims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func TestDeleteWipesProvisionBeforeRemovingVM(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vms", "provisioned")
	vm := testDiskVM(t, "provisioned", vmDir, filepath.Join(vmDir, "disk.qcow2"))
	writeTestCoWFile(t, filepath.Join(vmDir, "disk.qcow2"), nil)
	image := installer.ProvisionImagePath(vmDir)
	writeTestCoWFile(t, image, bytes.Repeat([]byte{0xa5}, 4096))
	writeTestRegistrations(t, c, vm)

	removeCalled := false
	err := c.deleteWithCoW(context.Background(), vm.Name, false, nil, func() error {
		removeCalled = true
		if installer.HasProvisionImage(vmDir) {
			return errors.New("provisioning image was not wiped before delete")
		}
		writeTestRegistrations(t, c)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !removeCalled {
		t.Fatal("delete callback was not called")
	}
	if _, err := os.Stat(image); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisioning image remains after delete, stat err=%v", err)
	}
}

func TestFullDeleteReportsWipedProvisionWhenVMRemainsRegistered(t *testing.T) {
	cases := []struct {
		name   string
		image  bool
		marker bool
		linked bool
	}{
		{name: "image", image: true},
		{name: "marker only", marker: true},
		{name: "nothing to wipe"},
		{name: "linked VM directory", image: true, marker: true, linked: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
			vmDir := filepath.Join(root, "vm")
			if tc.linked {
				realDir := filepath.Join(root, "real-vm")
				if err := os.Mkdir(realDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if runtime.GOOS == "windows" {
					if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", vmDir, realDir).CombinedOutput(); err != nil {
						t.Fatalf("create VM junction: %v (%s)", err, out)
					}
				} else if err := os.Symlink(realDir, vmDir); err != nil {
					t.Fatal(err)
				}
			}
			vm := testDiskVM(t, "vm", vmDir, filepath.Join(vmDir, "disk.qcow2"))
			writeTestRegistrations(t, c, vm)
			image := installer.ProvisionImagePath(vmDir)
			if tc.image {
				writeTestCoWFile(t, image, []byte("provision image"))
			}
			if tc.marker {
				installer.WriteProvisionReadyMarker(vmDir)
				if !installer.HasProvisionReadyMarker(vmDir) {
					t.Fatal("fixture ready marker is missing")
				}
			}
			removeErr := errors.New("reims-ctl refused to remove VM")
			err := c.deleteFull(context.Background(), vm.Name, nil, func() error {
				if _, err := os.Lstat(image); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("image was not removed before removeVM: %v", err)
				}
				if installer.HasProvisionReadyMarker(vmDir) {
					t.Fatal("ready marker was not cleared before removeVM")
				}
				return removeErr
			})
			if !errors.Is(err, removeErr) || strings.Contains(err.Error(), "provisioning media was already wiped") != (tc.image || tc.marker) {
				t.Fatalf("deleteFull = %v, want removeVM error and wiped notice only if media was removed", err)
			}
			var cleanupErr *DeleteCleanupError
			if errors.As(err, &cleanupErr) {
				t.Fatal("deleteFull reported that the VM was unregistered")
			}
			vms, err := readRegisteredVMs(c.registryDir)
			if err != nil || findRegisteredVM(vms, vm.Name).Directory != vmDir {
				t.Fatalf("VM registration changed: %+v, %v", vms, err)
			}
		})
	}
}

func TestKeepFilesWipesProvisionAfterUnregister(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vms", "provisioned")
	vm := testDiskVM(t, "provisioned", vmDir, filepath.Join(vmDir, "disk.qcow2"))
	writeTestCoWFile(t, filepath.Join(vmDir, "disk.qcow2"), nil)
	image := installer.ProvisionImagePath(vmDir)
	writeTestCoWFile(t, image, bytes.Repeat([]byte{0x5a}, 4096))
	writeTestRegistrations(t, c, vm)

	err := c.deleteWithCoW(context.Background(), vm.Name, true, nil, func() error {
		if _, err := os.Stat(image); err != nil {
			return fmt.Errorf("provisioning image was wiped before unregister: %w", err)
		}
		writeTestRegistrations(t, c)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if installer.HasProvisionImage(vmDir) {
		t.Fatal("provisioning image remains after keep-files delete")
	}
}

func writeTestProvisionWithMarkers(t *testing.T, vmDir string, imgPayload []byte) (string, map[string][]byte) {
	t.Helper()
	image := installer.ProvisionImagePath(vmDir)
	writeTestCoWFile(t, image, imgPayload)
	markers := map[string][]byte{
		".reims-go-provision-staged": []byte("staged-sentinel\n"),
		".reims-go-provision-ready":  []byte("ready-sentinel\n"),
		".reims-go-provision-wipe":   []byte("pending-sentinel\n"),
	}
	for name, data := range markers {
		writeTestCoWFile(t, filepath.Join(vmDir, name), data)
	}
	return image, markers
}

func assertProvisionAndMarkersUnchanged(t *testing.T, vmDir string, wantImg []byte, markers map[string][]byte) {
	t.Helper()
	gotImg, err := os.ReadFile(installer.ProvisionImagePath(vmDir))
	if err != nil {
		t.Fatalf("provisioning image missing: %v", err)
	}
	if !bytes.Equal(gotImg, wantImg) {
		t.Fatal("provisioning image content changed")
	}
	for name, want := range markers {
		got, err := os.ReadFile(filepath.Join(vmDir, name))
		if err != nil {
			t.Fatalf("marker %s missing: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("marker %s changed: got %q, want %q", name, got, want)
		}
	}
}

func TestDeletePreservesSharedInstallerAndFirmwareDirectory(t *testing.T) {
	cases := []struct {
		name          string
		otherTOML     func(targetDir string) string
		setupFile     func(targetDir string) string
		setupOther    func(t *testing.T, targetDir, otherDir string) string
		targetInOther bool
	}{
		{
			name: "other_vm_installer_absolute",
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "BaseSystem.img")
			},
			otherTOML: func(targetDir string) string {
				return fmt.Sprintf("disk = 'disk.qcow2'\n[q35]\nopencore = 'opencore.qcow2'\nfirmware_code = 'OVMF_CODE.fd'\nfirmware_vars = 'OVMF_VARS.fd'\ninstaller = %q\n",
					filepath.Join(targetDir, "BaseSystem.img"))
			},
		},
		{
			name: "other_vm_installer_relative",
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "shared-installer.img")
			},
			otherTOML: func(_ string) string {
				return "disk = 'disk.qcow2'\n[q35]\nopencore = 'opencore.qcow2'\nfirmware_code = 'OVMF_CODE.fd'\nfirmware_vars = 'OVMF_VARS.fd'\ninstaller = '../target/shared-installer.img'\n"
			},
		},
		{
			name:          "relative_path_with_leading_space",
			targetInOther: true,
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "shared.img")
			},
			otherTOML: func(_ string) string {
				return "disk = 'disk.qcow2'\n[q35]\ninstaller = ' target/shared.img'\n"
			},
		},
		{
			name: "symlink_before_parent",
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "shared.img")
			},
			setupOther: func(t *testing.T, targetDir, otherDir string) string {
				if runtime.GOOS == "windows" {
					// On Windows, ordinary Win32 paths (and reims-ctl) collapse
					// "link\.." lexically before evaluating junctions.
					elsewhere := filepath.Join(filepath.Dir(targetDir), "elsewhere", "sub")
					if err := os.MkdirAll(elsewhere, 0o700); err != nil {
						t.Fatal(err)
					}
					link := filepath.Join(otherDir, "link")
					if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, elsewhere).CombinedOutput(); err != nil {
						t.Fatalf("mklink /J: %v (%s)", err, out)
					}
					return `link\..\..\target\shared.img`
				}
				child := filepath.Join(targetDir, "child")
				if err := os.Mkdir(child, 0o700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(otherDir, "link")
				if err := os.Symlink(child, link); err != nil {
					t.Fatal(err)
				}
				return "link/../shared.img"
			},
		},
		{
			name: "other_vm_firmware_vars",
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "OVMF_VARS.fd")
			},
			otherTOML: func(targetDir string) string {
				return fmt.Sprintf("disk = 'disk.qcow2'\n[q35]\nopencore = 'opencore.qcow2'\nfirmware_code = 'OVMF_CODE.fd'\nfirmware_vars = %q\n",
					filepath.Join(targetDir, "OVMF_VARS.fd"))
			},
		},
		{
			name: "other_vm_opencore",
			setupFile: func(targetDir string) string {
				return filepath.Join(targetDir, "opencore.qcow2")
			},
			otherTOML: func(targetDir string) string {
				return fmt.Sprintf("disk = 'disk.qcow2'\n[q35]\nopencore = %q\nfirmware_code = 'OVMF_CODE.fd'\nfirmware_vars = 'OVMF_VARS.fd'\n",
					filepath.Join(targetDir, "opencore.qcow2"))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
			targetDir := filepath.Join(root, "vms", "target")
			otherDir := filepath.Join(root, "vms", "other")
			if tc.targetInOther {
				targetDir = filepath.Join(otherDir, " target")
			}
			target := testDiskVM(t, "target", targetDir, filepath.Join(targetDir, "disk.qcow2"))
			writeTestCoWFile(t, filepath.Join(targetDir, "disk.qcow2"), nil)
			writeTestCoWFile(t, tc.setupFile(targetDir), []byte("shared-media"))

			writeTestCoWFile(t, filepath.Join(otherDir, "disk.qcow2"), nil)
			if tc.setupOther != nil {
				path := tc.setupOther(t, targetDir, otherDir)
				writeTestCoWFile(t, filepath.Join(otherDir, "vm.toml"), []byte(fmt.Sprintf("disk = 'disk.qcow2'\n[q35]\ninstaller = %q\n", path)))
			} else {
				writeTestCoWFile(t, filepath.Join(otherDir, "vm.toml"), []byte(tc.otherTOML(targetDir)))
			}
			other := driver.VMInfo{Name: "other", Directory: otherDir}
			writeTestRegistrations(t, c, target, other)

			payload := bytes.Repeat([]byte{0x42}, 4096)
			_, markers := writeTestProvisionWithMarkers(t, targetDir, payload)

			// Full delete must refuse before wiping media or removing registration.
			err := c.deleteWithCoW(context.Background(), target.Name, false, nil, func() error {
				t.Fatal("removeVM must not run when another VM uses a file inside target dir")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "used by another registered VM") {
				t.Fatalf("full delete err = %v, want shared directory error", err)
			}
			assertProvisionAndMarkersUnchanged(t, targetDir, payload, markers)
			vms, regErr := readRegisteredVMs(c.registryDir)
			if regErr != nil || findRegisteredVM(vms, target.Name).Directory == "" {
				t.Fatalf("target registration should be preserved, vms=%+v err=%v", vms, regErr)
			}

			// --keep-files must unregister only, leaving shared directory's media intact.
			unregistered := false
			err = c.deleteWithCoW(context.Background(), target.Name, true, nil, func() error {
				unregistered = true
				writeTestRegistrations(t, c, other)
				return nil
			})
			if err != nil {
				t.Fatalf("keep-files delete err = %v", err)
			}
			if !unregistered {
				t.Fatal("keep-files delete did not unregister target")
			}
			assertProvisionAndMarkersUnchanged(t, targetDir, payload, markers)
			if got, err := os.ReadFile(tc.setupFile(targetDir)); err != nil || string(got) != "shared-media" {
				t.Fatalf("shared media after unregister = %q, %v", got, err)
			}
		})
	}
}

func TestDeleteRefusesHardLinkedProvisionImage(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vms", "linked")
	vm := testDiskVM(t, "linked", vmDir, filepath.Join(vmDir, "disk.qcow2"))
	writeTestCoWFile(t, filepath.Join(vmDir, "disk.qcow2"), nil)

	outside := filepath.Join(root, "outside.img")
	payload := bytes.Repeat([]byte{0x7c}, 4096)
	writeTestCoWFile(t, outside, payload)
	if err := os.Link(outside, installer.ProvisionImagePath(vmDir)); err != nil {
		t.Fatalf("os.Link: %v", err)
	}
	markers := map[string][]byte{
		".reims-go-provision-staged": []byte("staged\n"),
		".reims-go-provision-ready":  []byte("ready\n"),
		".reims-go-provision-wipe":   []byte("pending\n"),
	}
	for name, data := range markers {
		writeTestCoWFile(t, filepath.Join(vmDir, name), data)
	}
	writeTestRegistrations(t, c, vm)

	// Full delete must refuse before removeVM and preserve outside target, markers, and registration.
	err := c.deleteWithCoW(context.Background(), vm.Name, false, nil, func() error {
		t.Fatal("removeVM must not run when provisioning wipe refuses hard-linked image")
		return nil
	})
	if err == nil {
		t.Fatal("expected full delete to fail on hard-linked provisioning image")
	}
	assertProvisionAndMarkersUnchanged(t, vmDir, payload, markers)
	if got, err := os.ReadFile(outside); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("outside file changed: err=%v equal=%v", err, bytes.Equal(got, payload))
	}

	// --keep-files unregisters first, then reports post-unregister cleanup error with VMDeleted() == true.
	err = c.deleteWithCoW(context.Background(), vm.Name, true, nil, func() error {
		writeTestRegistrations(t, c)
		return nil
	})
	if err == nil {
		t.Fatal("expected keep-files delete to return wipe error for hard-linked provisioning image")
	}
	var deletedErr interface{ VMDeleted() bool }
	if !errors.As(err, &deletedErr) || !deletedErr.VMDeleted() {
		t.Fatalf("expected error with VMDeleted() == true, got %T: %v", err, err)
	}
	assertProvisionAndMarkersUnchanged(t, vmDir, payload, markers)
	if got, err := os.ReadFile(outside); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("outside file changed after keep-files: err=%v equal=%v", err, bytes.Equal(got, payload))
	}
}

func TestDeleteWaitsForProvisionDiskLockAndKeepsSystemDiskCloneUnregisterable(t *testing.T) {
	for _, keepFiles := range []bool{false, true} {
		mode := "full_delete"
		if keepFiles {
			mode = "keep_files"
		}
		t.Run(mode+"_waits_for_provision_lock", func(t *testing.T) {
			root := t.TempDir()
			imagesDir := filepath.Join(root, "images")
			regDir := filepath.Join(root, "registry")
			importer := &Client{imagesDir: imagesDir, registryDir: regDir}
			deleter := &Client{imagesDir: imagesDir, registryDir: regDir}

			vmDir := filepath.Join(root, "vms", "locked-prov")
			vm := testDiskVM(t, "locked-prov", vmDir, filepath.Join(vmDir, "disk.qcow2"))
			writeTestCoWFile(t, filepath.Join(vmDir, "disk.qcow2"), nil)
			provPath := installer.ProvisionImagePath(vmDir)
			writeTestCoWFile(t, provPath, bytes.Repeat([]byte{0xab}, 4096))
			writeTestRegistrations(t, deleter, vm)

			releaseImportLock, err := importer.LockCoWDisks(context.Background(), provPath)
			if err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				done <- deleter.deleteWithCoW(context.Background(), vm.Name, keepFiles, nil, func() error {
					writeTestRegistrations(t, deleter)
					if !keepFiles {
						return os.RemoveAll(vmDir)
					}
					return nil
				})
			}()

			select {
			case err := <-done:
				releaseImportLock()
				t.Fatalf("delete finished while importer held provision disk lock: %v", err)
			case <-time.After(150 * time.Millisecond):
			}

			// Provision image must still exist untouched while importer holds the lock.
			if !installer.HasProvisionImage(vmDir) {
				releaseImportLock()
				t.Fatal("provision image was wiped while importer held its disk lock")
			}
			releaseImportLock()

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("delete after lock release failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for delete after lock release")
			}
			if installer.HasProvisionImage(vmDir) {
				t.Fatal("provision image remained after delete completed")
			}
		})
	}

	t.Run("keep_files_allows_unregister_when_system_disk_has_cow_clone_and_lock", func(t *testing.T) {
		root := t.TempDir()
		imagesDir := filepath.Join(root, "images")
		regDir := filepath.Join(root, "registry")
		other := &Client{imagesDir: imagesDir, registryDir: regDir}
		c := &Client{imagesDir: imagesDir, registryDir: regDir}

		parentDir := filepath.Join(root, "vms", "parent")
		childDir := filepath.Join(root, "vms", "child")
		parentDisk := filepath.Join(parentDir, "disk.qcow2")
		childDisk := filepath.Join(childDir, "overlay.qcow2")
		writeTestCoWFile(t, parentDisk, nil)
		writeTestCoWFile(t, childDisk, testBackingHeader(parentDisk))
		parent := testDiskVM(t, "parent", parentDir, parentDisk)
		child := testDiskVM(t, "child", childDir, childDisk)
		writeTestRegistrations(t, c, parent, child)

		provPath := installer.ProvisionImagePath(parentDir)
		writeTestCoWFile(t, provPath, bytes.Repeat([]byte{0x33}, 4096))

		// Another client holds the lock on the parent's system disk while a child clone uses it.
		releaseSystemDisk, err := other.LockCoWDisks(context.Background(), parentDisk)
		if err != nil {
			t.Fatal(err)
		}
		defer releaseSystemDisk()

		unregistered := false
		if err := c.deleteWithCoW(context.Background(), parent.Name, true, nil, func() error {
			unregistered = true
			writeTestRegistrations(t, c, child)
			return nil
		}); err != nil {
			t.Fatalf("keep-files delete should succeed when only system disk is cloned/locked: %v", err)
		}
		if !unregistered {
			t.Fatal("expected parent to be unregistered")
		}
		if installer.HasProvisionImage(parentDir) {
			t.Fatal("independent provision image should have been wiped after unregister")
		}
	})

}

func TestKeepFilesRejectsZeroByteProvisionBackedByChild(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	parentDir := filepath.Join(root, "vms", "parent")
	childDir := filepath.Join(root, "vms", "child")

	parentDisk := filepath.Join(parentDir, "disk.qcow2")
	writeTestCoWFile(t, parentDisk, nil)
	zeroProv, markers := writeTestProvisionWithMarkers(t, parentDir, nil)

	childDisk := filepath.Join(childDir, "overlay.qcow2")
	writeTestCoWFile(t, childDisk, testBackingHeader(zeroProv))

	parent := testDiskVM(t, "parent", parentDir, parentDisk)
	child := testDiskVM(t, "child", childDir, childDisk)
	writeTestRegistrations(t, c, parent, child)

	err := c.deleteWithCoW(context.Background(), parent.Name, true, nil, func() error {
		t.Fatal("removeVM must not run when 0-byte provisioning image is referenced by child VM")
		return nil
	})
	assertCoWInUse(t, err, child.Name)

	if st, statErr := os.Lstat(zeroProv); statErr != nil || st.Size() != 0 {
		t.Fatalf("0-byte provisioning image should remain intact: st=%v err=%v", st, statErr)
	}
	assertProvisionAndMarkersUnchanged(t, parentDir, nil, markers)
	vms, regErr := readRegisteredVMs(c.registryDir)
	if regErr != nil || findRegisteredVM(vms, parent.Name).Directory == "" {
		t.Fatalf("parent registration should remain intact, vms=%+v err=%v", vms, regErr)
	}
}

func TestKeepFilesRemoveVMFailurePreservesProvision(t *testing.T) {
	root := t.TempDir()
	c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry")}
	vmDir := filepath.Join(root, "vms", "running")
	vm := testDiskVM(t, "running", vmDir, filepath.Join(vmDir, "disk.qcow2"))
	writeTestCoWFile(t, filepath.Join(vmDir, "disk.qcow2"), nil)
	payload := bytes.Repeat([]byte{0x66}, 4096)
	_, markers := writeTestProvisionWithMarkers(t, vmDir, payload)
	writeTestRegistrations(t, c, vm)

	wantErr := errors.New("running is running: stop it first")
	err := c.deleteWithCoW(context.Background(), vm.Name, true, nil, func() error {
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	var deletedErr interface{ VMDeleted() bool }
	if errors.As(err, &deletedErr) && deletedErr.VMDeleted() {
		t.Fatalf("pre-unregister failure must not report VMDeleted() == true: %v", err)
	}
	assertProvisionAndMarkersUnchanged(t, vmDir, payload, markers)
}
