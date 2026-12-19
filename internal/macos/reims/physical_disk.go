package reims

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	if !host.Platform().RawDisk || !c.rawSupported {
		return nil, errors.New(i18n.T(c.Locale, "validate.raw_disk_requires_runtime"))
	}
	candidates, err := host.ListRawPartitions(c.dataRoot)
	if err != nil {
		return nil, err
	}
	return installDisks(candidates), nil
}

func (c *Client) VerifyInstallDisk(path, identity string) error {
	disks, err := c.PhysicalInstallDisks()
	if err != nil {
		return err
	}
	for _, d := range disks {
		if d.DevicePath == path && d.Identity == identity {
			return nil
		}
	}
	return errors.New(i18n.T(c.Locale, "devices.physical"))
}

func SavePhysicalBinding(dir, id string) error {
	if dir == "" || id == "" {
		return os.ErrInvalid
	}
	return atomicfile.Write(filepath.Join(dir, physicalBindingFile), []byte(id), 0600)
}

func (c *Client) checkPhysicalBinding(vm VMDetail) error {
	path := vm.DiskPath()
	if !IsWindowsRawDevicePath(path) {
		return nil
	}
	if !c.rawSupported {
		return errors.New(i18n.T(c.Locale, "validate.raw_disk_requires_runtime"))
	}
	raw, err := os.ReadFile(filepath.Join(vm.Directory, physicalBindingFile))
	if errors.Is(err, os.ErrNotExist) {
		// Existing CLI raw-volume imports predate the wizard's disk binding.
		if !strings.HasPrefix(strings.ToLower(path), `\\.\physicaldrive`) {
			return nil
		}
		list, err := host.ListRawPartitions(c.dataRoot)
		if err != nil {
			return err
		}
		for _, d := range list {
			if d.Offline && !d.ReadOnly && strings.EqualFold(d.DevicePath, path) {
				return nil
			}
		}
		return errors.New(i18n.T(c.Locale, "devices.physical"))
	}
	if err != nil {
		return err
	}
	return c.VerifyInstallDisk(path, string(raw))
}
