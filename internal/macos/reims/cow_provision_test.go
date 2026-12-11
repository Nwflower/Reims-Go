package reims

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func seedProvisionArtifacts(t *testing.T, vmDir string) string {
	t.Helper()
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	img := installer.ProvisionImagePath(vmDir)
	if err := os.WriteFile(img, []byte("secret-provision-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-provision-staged"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installer.WriteProvisionReadyMarker(vmDir)
	return img
}

func TestDeletePreservesProvisionImageWhenGuardsReject(t *testing.T) {
	t.Run("cow_child_blocks_delete", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg"), imagesDir: filepath.Join(root, "images")}
		parentDir := filepath.Join(root, "vms", "parent")
		childDir := filepath.Join(root, "vms", "child")
		parentDisk := filepath.Join(parentDir, "disk.qcow2")
		childDisk := filepath.Join(childDir, "disk.qcow2")
		writeTestCoWFile(t, parentDisk, []byte("parent"))
		writeTestCoWFile(t, childDisk, testBackingHeader(parentDisk))
		parentVM := testDiskVM(t, "parent", parentDir, parentDisk)
		childVM := testDiskVM(t, "child", childDir, childDisk)
		img := seedProvisionArtifacts(t, parentDir)
		writeTestRegistrations(t, c, parentVM, childVM)

		err := c.deleteWithCoW(context.Background(), "parent", false, nil, func() error {
			t.Fatal("removeVM must not run when CoW child exists")
			return nil
		})
		assertCoWInUse(t, err, "child")
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("provision image damaged after rejected delete: %q, %v", got, rerr)
		}
		if !installer.HasProvisionStagedMarker(parentDir) || !installer.HasProvisionReadyMarker(parentDir) {
			t.Fatal("provision markers cleared after rejected delete")
		}
	})

	t.Run("shared_dir_blocks_delete", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		sharedDir := filepath.Join(root, "vms", "shared")
		disk := filepath.Join(sharedDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vmA := testDiskVM(t, "a", sharedDir, disk)
		vmB := driver.VMInfo{Name: "b", Directory: sharedDir}
		img := seedProvisionArtifacts(t, sharedDir)
		writeTestRegistrations(t, c, vmA, vmB)

		err := c.deleteWithCoW(context.Background(), "a", false, nil, func() error {
			t.Fatal("removeVM must not run when directory is shared")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "used by another registered VM") {
			t.Fatalf("expected shared-dir rejection, got %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("provision image damaged on shared-dir rejection: %q, %v", got, rerr)
		}
	})
}

func TestDeleteFullWipesProvisionImageAndAnnotatesFailedRemove(t *testing.T) {
	root := t.TempDir()
	c := &Client{registryDir: filepath.Join(root, "reg")}
	vmDir := filepath.Join(root, "vms", "solo")
	disk := filepath.Join(vmDir, "disk.qcow2")
	writeTestCoWFile(t, disk, []byte("disk"))
	vm := testDiskVM(t, "solo", vmDir, disk)
	img := seedProvisionArtifacts(t, vmDir)
	writeTestRegistrations(t, c, vm)

	removeFailed := errors.New("reims-ctl delete failed")
	err := c.deleteWithCoW(context.Background(), "solo", false, nil, func() error {
		if _, statErr := os.Lstat(img); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("provision image should be wiped before removeVM, got %v", statErr)
		}
		return removeFailed
	})
	if !errors.Is(err, removeFailed) || !strings.Contains(err.Error(), "provisioning media already wiped") {
		t.Fatalf("expected annotated failure when still registered after wipe, got %v", err)
	}
}

func TestDeleteKeepFilesProvisionBehaviorAndCleanupError(t *testing.T) {
	t.Run("shared_dir_preserves_provision", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		sharedDir := filepath.Join(root, "vms", "shared")
		disk := filepath.Join(sharedDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vmA := testDiskVM(t, "a", sharedDir, disk)
		vmB := driver.VMInfo{Name: "b", Directory: sharedDir}
		img := seedProvisionArtifacts(t, sharedDir)
		writeTestRegistrations(t, c, vmA, vmB)

		err := c.deleteWithCoW(context.Background(), "a", true, nil, func() error {
			writeTestRegistrations(t, c, vmB)
			return nil
		})
		if err != nil {
			t.Fatalf("keep-files delete failed: %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("shared provision image must survive keep-files delete: %q, %v", got, rerr)
		}
	})

	t.Run("exclusive_dir_wipes_after_unregister", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "solo")
		disk := filepath.Join(vmDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vm := testDiskVM(t, "solo", vmDir, disk)
		img := seedProvisionArtifacts(t, vmDir)
		writeTestRegistrations(t, c, vm)

		err := c.deleteWithCoW(context.Background(), "solo", true, nil, func() error {
			if _, statErr := os.Lstat(img); statErr != nil {
				t.Fatalf("provision image wiped prematurely before unregister: %v", statErr)
			}
			writeTestRegistrations(t, c)
			return nil
		})
		if err != nil {
			t.Fatalf("keep-files delete failed: %v", err)
		}
		if _, statErr := os.Lstat(img); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected exclusive provision image to be wiped after unregister, got %v", statErr)
		}
	})

	t.Run("non_regular_provision_returns_cleanup_error_after_unregister", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "dirprov")
		if err := os.MkdirAll(installer.ProvisionImagePath(vmDir), 0o755); err != nil {
			t.Fatal(err)
		}
		vm := driver.VMInfo{Name: "dirprov", Directory: vmDir}
		writeTestRegistrations(t, c, vm)

		err := c.deleteWithCoW(context.Background(), "dirprov", true, nil, func() error {
			writeTestRegistrations(t, c)
			return nil
		})
		var cleanupErr *DeleteCleanupError
		if !errors.As(err, &cleanupErr) || !cleanupErr.VMUnregistered() {
			t.Fatalf("expected DeleteCleanupError after unregister, got %v", err)
		}
	})

	t.Run("error_after_unregister_still_wipes_and_marks_unregistered", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "solo")
		disk := filepath.Join(vmDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vm := testDiskVM(t, "solo", vmDir, disk)
		img := seedProvisionArtifacts(t, vmDir)
		writeTestRegistrations(t, c, vm)

		subprocErr := errors.New("subprocess exited non-zero after saving registry")
		err := c.deleteWithCoW(context.Background(), "solo", true, nil, func() error {
			writeTestRegistrations(t, c)
			return subprocErr
		})
		var cleanupErr *DeleteCleanupError
		if !errors.As(err, &cleanupErr) || !cleanupErr.VMUnregistered() {
			t.Fatalf("expected DeleteCleanupError with VMUnregistered, got %v", err)
		}
		if !errors.Is(err, subprocErr) {
			t.Fatalf("expected original subprocess error preserved, got %v", err)
		}
		if _, statErr := os.Lstat(img); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected exclusive provision image to be wiped after post-unregister error, got %v", statErr)
		}
	})

	t.Run("junction_shared_dir_preserves_provision", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows junction test")
		}
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		realDir := filepath.Join(root, "vms", "real")
		juncDir := filepath.Join(root, "vms", "junc")
		disk := filepath.Join(realDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", juncDir, realDir).CombinedOutput(); err != nil {
			t.Skipf("mklink /J unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		vmA := testDiskVM(t, "a", realDir, disk)
		vmB := driver.VMInfo{Name: "b", Directory: juncDir}
		img := seedProvisionArtifacts(t, realDir)
		writeTestRegistrations(t, c, vmA, vmB)

		err := c.deleteWithCoW(context.Background(), "a", true, nil, func() error {
			writeTestRegistrations(t, c, vmB)
			return nil
		})
		if err != nil {
			t.Fatalf("keep-files delete failed: %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("junction-shared provision image was wiped: %q, %v", got, rerr)
		}
	})
}

func TestDeleteGuardsAuxiliaryFilesRunningAndNoConfig(t *testing.T) {
	t.Run("other_vm_auxiliary_file_inside_dir_blocks_before_wipe", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		dirA := filepath.Join(root, "vms", "a")
		dirB := filepath.Join(root, "vms", "b")
		diskA := filepath.Join(dirA, "disk.qcow2")
		diskB := filepath.Join(dirB, "disk.qcow2")
		sharedOC := filepath.Join(dirA, "OpenCore.img")
		writeTestCoWFile(t, diskA, []byte("a"))
		writeTestCoWFile(t, diskB, []byte("b"))
		writeTestCoWFile(t, sharedOC, []byte("oc"))
		vmA := testDiskVM(t, "a", dirA, diskA)
		vmB := testDiskVM(t, "b", dirB, diskB)
		extra := fmt.Sprintf("\n[q35]\nopencore = %q\n", sharedOC)
		bToml := filepath.Join(dirB, "vm.toml")
		raw, err := os.ReadFile(bToml)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bToml, append(raw, []byte(extra)...), 0o600); err != nil {
			t.Fatal(err)
		}
		img := seedProvisionArtifacts(t, dirA)
		writeTestRegistrations(t, c, vmA, vmB)

		err = c.deleteWithCoW(context.Background(), "a", false, nil, func() error {
			t.Fatal("removeVM must not run when another VM references auxiliary file inside dir")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "used by another registered VM") {
			t.Fatalf("expected shared-dir rejection for auxiliary file, got %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("provision image wiped despite auxiliary-file guard: %q, %v", got, rerr)
		}
	})

	t.Run("no_vm_toml_defers_wipe_until_unregistered", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "broken")
		img := seedProvisionArtifacts(t, vmDir)
		vm := driver.VMInfo{Name: "broken", Directory: vmDir}
		writeTestRegistrations(t, c, vm)

		removeErr := errors.New("reims-ctl refused running broken vm")
		err := c.deleteWithCoW(context.Background(), "broken", false, nil, func() error {
			if _, statErr := os.Lstat(img); statErr != nil {
				t.Fatalf("provision image should not be wiped before unregister when vm.toml is absent: %v", statErr)
			}
			return removeErr
		})
		if !errors.Is(err, removeErr) {
			t.Fatalf("expected original error, got %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("provision image damaged on failed no-config delete: %q, %v", got, rerr)
		}
	})

	t.Run("directory_at_provision_path_does_not_block_full_delete", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "dirprov")
		disk := filepath.Join(vmDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vm := testDiskVM(t, "dirprov", vmDir, disk)
		if err := os.MkdirAll(installer.ProvisionImagePath(vmDir), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestRegistrations(t, c, vm)

		called := false
		err := c.deleteWithCoW(context.Background(), "dirprov", false, nil, func() error {
			called = true
			writeTestRegistrations(t, c)
			return os.RemoveAll(vmDir)
		})
		if err != nil || !called {
			t.Fatalf("expected full delete to proceed when provision path is a directory, called=%v err=%v", called, err)
		}
	})

	t.Run("live_qemu_pid_skips_pre_wipe_without_blocking_stopped_vm", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "running")
		disk := filepath.Join(vmDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vm := testDiskVM(t, "running", vmDir, disk)
		img := seedProvisionArtifacts(t, vmDir)
		if err := os.WriteFile(filepath.Join(vmDir, "qemu.pid"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
		writeTestRegistrations(t, c, vm)

		runningErr := errors.New("reims-ctl: running is running: stop it first")
		err := c.deleteWithCoW(context.Background(), "running", false, nil, func() error {
			// Provision image must still exist when removeVM is invoked so
			// reims-ctl's running-VM rejection never destroys provisioning media.
			if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
				t.Fatalf("provision image damaged before removeVM despite live qemu.pid: %q, %v", got, rerr)
			}
			return runningErr
		})
		if !errors.Is(err, runningErr) {
			t.Fatalf("expected removeVM running error, got %v", err)
		}
		if got, rerr := os.ReadFile(img); rerr != nil || string(got) != "secret-provision-payload" {
			t.Fatalf("provision image damaged after rejected delete: %q, %v", got, rerr)
		}
	})

	t.Run("unconfirmed_unregistration_after_wipe_returns_error", func(t *testing.T) {
		root := t.TempDir()
		c := &Client{registryDir: filepath.Join(root, "reg")}
		vmDir := filepath.Join(root, "vms", "stuck")
		disk := filepath.Join(vmDir, "disk.qcow2")
		writeTestCoWFile(t, disk, []byte("disk"))
		vm := testDiskVM(t, "stuck", vmDir, disk)
		seedProvisionArtifacts(t, vmDir)
		writeTestRegistrations(t, c, vm)

		// removeVM returns nil, but neither removes vmDir nor unregisters the VM.
		err := c.deleteWithCoW(context.Background(), "stuck", false, nil, func() error {
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "still registered") {
			t.Fatalf("expected error when VM stays registered after provisioning wipe, got %v", err)
		}
	})
}
