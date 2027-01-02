package reims

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/registry"
)

// RegisterVMDirectory adds an existing reims-ctl VM directory to this data
// root's registry, as if reims-ctl create had made it there. The VM's files
// are never moved or changed, and fields written to vms.toml by other
// reims-ctl versions are kept.
func RegisterVMDirectory(dataRoot, dir string) (driver.VMInfo, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return driver.VMInfo{}, errors.New("usage: reims-go vm import <directory>")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return driver.VMInfo{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return driver.VMInfo{}, fmt.Errorf("look at %s: %w", abs, err)
	}
	if !info.IsDir() {
		return driver.VMInfo{}, fmt.Errorf("%s is not a directory", abs)
	}
	doc, err := ReadVMToml(abs)
	if errors.Is(err, os.ErrNotExist) {
		return driver.VMInfo{}, fmt.Errorf("%s holds no vm.toml: is it a reims-ctl VM directory?", abs)
	}
	if err != nil {
		return driver.VMInfo{}, fmt.Errorf("read %s: %w", filepath.Join(abs, "vm.toml"), err)
	}
	nameValue, _ := lookupCaseInsensitive(doc.root, "name")
	vmName, _ := nameValue.(string)
	if vmName == "" {
		return driver.VMInfo{}, fmt.Errorf("%s names no VM in vm.toml", filepath.Join(abs, "vm.toml"))
	}
	// The create path trims and then matches reVMName; a vm.toml holding
	// anything else could not have come from this tool and its name would not
	// survive a round trip through reims-ctl's positional arguments.
	if !reVMName.MatchString(vmName) {
		return driver.VMInfo{}, fmt.Errorf("vm.toml names the VM %q, which cannot be a VM name: use 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit", vmName)
	}
	if disk, err := vmSystemDisk(abs); err == nil && disk != "" && !IsWindowsRawDevicePath(disk) {
		if _, statErr := os.Stat(disk); statErr != nil {
			return driver.VMInfo{}, fmt.Errorf("its system disk %s: %w", disk, statErr)
		}
	}

	store := registry.Store{Dir: registryDirForDataRoot(dataRoot)}
	err = store.UpdateRegistry(context.Background(), func(r *registry.Registry) error {
		return r.Append(vmName, abs)
	})
	if err != nil {
		return driver.VMInfo{}, err
	}
	return driver.VMInfo{Name: vmName, DriverID: driver.BuiltinReimsMacOSDriverID, Directory: abs}, nil
}
