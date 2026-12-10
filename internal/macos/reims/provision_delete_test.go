package reims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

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
