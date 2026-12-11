package reims

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
}
