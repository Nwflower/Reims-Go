package reims

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const physicalBindingFile = ".reims-go-physical-id"

func installDisks(candidates []host.RawDiskCandidate) []host.RawDiskCandidate {
	counts := make(map[string]int)
	for _, d := range candidates {
		counts[d.Identity]++
	}
	var out []host.RawDiskCandidate
	for _, d := range candidates {
		if d.Offline && !d.ReadOnly && d.PartitionNumber == 0 && d.Identity != "" && counts[d.Identity] == 1 &&
			d.DevicePath == fmt.Sprintf(`\\.\PhysicalDrive%d`, d.DiskNumber) {
			out = append(out, d)
		}
	}
	return out
}

func (c *Client) PhysicalInstallDisks() ([]host.RawDiskCandidate, error) {
	if c.listPhysicalDisks == nil {
		return nil, errors.New(i18n.T(c.Locale, "validate.raw_disk_requires_runtime"))
	}
	candidates, err := c.listPhysicalDisks()
	if err != nil {
		return nil, err
	}
	return installDisks(candidates), nil
}

func (c *Client) VerifyInstallDisk(path, identity string) error {
	if identity == "" || !host.IsWindowsWholeDiskPath(path) {
		return c.physicalDiskError()
	}
	disks, err := c.PhysicalInstallDisks()
	if err != nil {
		return err
	}
	for _, d := range disks {
		if strings.EqualFold(d.DevicePath, path) && d.Identity == identity {
			return nil
		}
	}
	return c.physicalDiskError()
}

func (c *Client) physicalDiskError() error {
	return errors.New(i18n.T(c.Locale, "physical_disk.unverified"))
}

func savePhysicalBinding(dir, id string) error {
	return atomicfile.Write(filepath.Join(dir, physicalBindingFile), []byte(id), 0600)
}

// runPhysicalCreate executes under the disk and registry locks. A partial
// registration without its binding will fail the same launch check as a lost binding.
func (c *Client) runPhysicalCreate(ctx context.Context, opts CreateOpts, args []string, stdout, stderr io.Writer) error {
	if err := c.VerifyInstallDisk(opts.Disk, opts.PhysicalDiskID); err != nil {
		return err
	}
	if err := c.run(ctx, stdout, stderr, args...); err != nil {
		return err
	}
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	vm := findRegisteredVM(vms, opts.Name)
	if vm.Directory == "" {
		return c.physicalDiskError()
	}
	actual, err := vmSystemDisk(vm.Directory)
	if err != nil {
		return err
	}
	if !newDiskMatch(opts.Disk).matches(actual) {
		return c.physicalDiskError()
	}
	return savePhysicalBinding(vm.Directory, opts.PhysicalDiskID)
}

func (c *Client) verifyLockedSystemDisk(vm driver.VMInfo, disk diskMatch) error {
	if vm.Directory == "" {
		return errors.New("VM registration changed while waiting for its disk lock")
	}
	current, err := vmSystemDisk(vm.Directory)
	if err != nil {
		return err
	}
	if !disk.matches(current) {
		return fmt.Errorf("system disk for %s changed while waiting for its lock", vm.Name)
	}
	return c.checkPhysicalBinding(VMDetail{Directory: vm.Directory, Disk: current})
}

func (c *Client) checkDiskRuntime(path string) error {
	if c.listPhysicalDisks == nil && IsWindowsRawDevicePath(path) {
		return errors.New(i18n.T(c.Locale, "validate.raw_disk_requires_runtime"))
	}
	return nil
}

func (c *Client) checkPhysicalBinding(vm VMDetail) error {
	path := vm.DiskPath()
	if err := c.checkDiskRuntime(path); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(vm.Directory, physicalBindingFile))
	if errors.Is(err, os.ErrNotExist) {
		if host.IsWindowsWholeDiskPath(path) {
			return c.physicalDiskError()
		}
		return nil
	}
	if err != nil {
		return err
	}
	return c.VerifyInstallDisk(strings.ReplaceAll(path, "/", `\`), string(raw))
}
