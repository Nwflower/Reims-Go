package reims

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
	"github.com/pelletier/go-toml/v2"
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

	regDir := registryDirForDataRoot(dataRoot)
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		return driver.VMInfo{}, err
	}
	regPath := filepath.Join(regDir, "vms.toml")
	raw, err := readVMMetadata(regPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return driver.VMInfo{}, err
	}
	registry := map[string]any{}
	if len(raw) > 0 {
		if err := toml.Unmarshal(raw, &registry); err != nil {
			return driver.VMInfo{}, fmt.Errorf("parse %s: %w", regPath, err)
		}
	}
	var entries []any
	if value, ok := registry["vm"]; ok && value != nil {
		list, ok := value.([]any)
		if !ok {
			return driver.VMInfo{}, fmt.Errorf("invalid VM entries in %s", regPath)
		}
		entries = list
	}
	for _, entry := range entries {
		fields, ok := entry.(map[string]any)
		if !ok {
			return driver.VMInfo{}, fmt.Errorf("invalid VM entry in %s", regPath)
		}
		registeredName, _ := fields["name"].(string)
		registeredDir, _ := fields["dir"].(string)
		if strings.EqualFold(registeredName, vmName) {
			return driver.VMInfo{}, fmt.Errorf("a VM named %q is already registered", registeredName)
		}
		if registeredDir != "" && samePathString(registeredDir, abs) {
			return driver.VMInfo{}, fmt.Errorf("%s is already registered as %q", abs, registeredName)
		}
	}
	registry["vm"] = append(entries, map[string]any{"name": vmName, "dir": abs})
	out, err := toml.Marshal(registry)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if err := atomicfile.Write(regPath, out, 0o600); err != nil {
		return driver.VMInfo{}, err
	}
	return driver.VMInfo{Name: vmName, DriverID: driver.BuiltinReimsMacOSDriverID, Directory: abs}, nil
}

// UnregisterVMDirectory removes the registry entry for the VM named name (or
// living in dir), keeping every other entry and field written by other
// reims-ctl versions. It is a no-op when the registry or entry is absent.
func UnregisterVMDirectory(dataRoot, name, dir string) error {
	regPath := filepath.Join(registryDirForDataRoot(dataRoot), "vms.toml")
	raw, err := readVMMetadata(regPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	registry := map[string]any{}
	if len(raw) > 0 {
		if err := toml.Unmarshal(raw, &registry); err != nil {
			return fmt.Errorf("parse %s: %w", regPath, err)
		}
	}
	entries, ok := registry["vm"].([]any)
	if !ok {
		return nil
	}
	kept := make([]any, 0, len(entries))
	removed := false
	for _, entry := range entries {
		fields, ok := entry.(map[string]any)
		if !ok {
			kept = append(kept, entry)
			continue
		}
		registeredName, _ := fields["name"].(string)
		registeredDir, _ := fields["dir"].(string)
		if (name != "" && strings.EqualFold(registeredName, name)) ||
			(dir != "" && registeredDir != "" && samePathString(registeredDir, dir)) {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	if len(kept) == 0 {
		delete(registry, "vm")
	} else {
		registry["vm"] = kept
	}
	out, err := toml.Marshal(registry)
	if err != nil {
		return err
	}
	return atomicfile.Write(regPath, out, 0o600)
}

// UpdateVMRegistrationDir rewrites the absolute directory of a registered VM
// after its directory has been relocated. Other fields written by other
// reims-ctl versions are preserved. If the VM is not registered, it registers
// the new directory instead.
func UpdateVMRegistrationDir(dataRoot, name, newDir string) error {
	name = strings.TrimSpace(name)
	newDir = filepath.Clean(strings.TrimSpace(newDir))
	if name == "" || newDir == "" {
		return errors.New("usage: update VM registration <name> <dir>")
	}
	regDir := registryDirForDataRoot(dataRoot)
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		return err
	}
	regPath := filepath.Join(regDir, "vms.toml")
	raw, err := readVMMetadata(regPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	registry := map[string]any{}
	if len(raw) > 0 {
		if err := toml.Unmarshal(raw, &registry); err != nil {
			return fmt.Errorf("parse %s: %w", regPath, err)
		}
	}
	var entries []any
	if value, ok := registry["vm"]; ok && value != nil {
		list, ok := value.([]any)
		if !ok {
			return fmt.Errorf("invalid VM entries in %s", regPath)
		}
		entries = list
	}
	updated := false
	for _, entry := range entries {
		fields, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		registeredName, _ := fields["name"].(string)
		if strings.EqualFold(registeredName, name) {
			fields["dir"] = newDir
			updated = true
			break
		}
	}
	if !updated {
		registry["vm"] = append(entries, map[string]any{"name": name, "dir": newDir})
	}
	out, err := toml.Marshal(registry)
	if err != nil {
		return err
	}
	return atomicfile.Write(regPath, out, 0o600)
}
