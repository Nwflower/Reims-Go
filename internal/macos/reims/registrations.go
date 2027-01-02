package reims

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/pelletier/go-toml/v2"
)

// ListRegisteredVMs reads the existing reims-ctl registry, including custom
// directories, without loading a runtime or changing the registry.
// Format: reims-vgpu 3731afd, crates/reims-ctl/src/vm.rs:974-1002.
func ListRegisteredVMs(dataRoot string) ([]driver.VMInfo, error) {
	return readRegisteredVMs(registryDirForDataRoot(dataRoot))
}

func registryDirForDataRoot(dataRoot string) string { return registry.Dir(dataRoot) }

type registeredVMEntry = registry.Entry
type registeredVMRegistry = registry.Registry

func readRegisteredVMs(dir string) ([]driver.VMInfo, error) {
	return registry.Read(dir, readVMMetadata)
}

// RelocateRegisteredVMs rewrites stale absolute VM directories in reims-ctl's
// vms.toml after a data folder has been moved to a new location.
func RelocateRegisteredVMs(dataRoot, previousDataRoot string) (int, error) {
	return relocateRegisteredVMsInDir(registryDirForDataRoot(dataRoot), dataRoot, previousDataRoot)
}

func relocateRegisteredVMsInDir(registryDir, dataRoot, previousDataRoot string) (int, error) {
	dataRoot = strings.TrimSpace(dataRoot)
	if dataRoot == "" || registryDir == "" {
		return 0, nil
	}
	dataRoot = filepath.Clean(dataRoot)
	previousDataRoot = strings.TrimSpace(previousDataRoot)
	if previousDataRoot != "" {
		previousDataRoot = filepath.Clean(previousDataRoot)
	}

	defaultVMsDir := filepath.Join((&config.Config{DataRoot: dataRoot}).XDGDataDir(), "reims-ctl", "vms")
	updated := 0
	store := registry.Store{Dir: registryDir}
	err := store.UpdateRegistry(context.Background(), func(r *registry.Registry) error {
		for i, entry := range r.VMs {
			next, ok := relocatedVMDir(entry.Name, entry.Dir, dataRoot, previousDataRoot, defaultVMsDir)
			if ok && !samePathString(entry.Dir, next) {
				r.VMs[i].Dir = next
				updated++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

func relocatedVMDir(name, cleanDir, dataRoot, previousDataRoot, defaultVMsDir string) (string, bool) {
	if previousDataRoot != "" && !samePathString(previousDataRoot, dataRoot) {
		if rel, ok := config.RelativeDataPath(previousDataRoot, cleanDir); ok {
			candidate := filepath.Join(dataRoot, rel)
			if hasVMConfig(candidate) || (!hasVMConfig(cleanDir) && isExistingDir(candidate)) {
				return candidate, true
			}
		}
	}
	// The saved data root may already have been updated by an older client.
	// Fall back to the managed layout even if the previous root was unrelated.
	leaf, ok := managedDefaultVMLeaf(cleanDir)
	if !ok {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(cleanDir, "vm.toml")); !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	candidate := filepath.Join(defaultVMsDir, leaf)
	var cfg struct {
		Name string `toml:"name"`
	}
	if raw, err := readVMMetadata(filepath.Join(candidate, "vm.toml")); err == nil &&
		toml.Unmarshal(raw, &cfg) == nil && cfg.Name == name {
		return candidate, true
	}
	return "", false
}

// managedDefaultVMLeaf extracts the VM directory name only when cleanDir has
// the managed default layout (<root>/data/reims-ctl/vms/<leaf>), so an
// unmounted external or custom VM path is never mistaken for a moved default VM.
func managedDefaultVMLeaf(cleanDir string) (string, bool) {
	if !filepath.IsAbs(cleanDir) {
		return "", false
	}
	leaf := strings.TrimSpace(filepath.Base(cleanDir))
	if leaf == "" || leaf == "." || leaf == ".." || leaf == string(filepath.Separator) {
		return "", false
	}
	vmsDir := filepath.Dir(cleanDir)
	ctlDir := filepath.Dir(vmsDir)
	dataDir := filepath.Dir(ctlDir)
	if !strings.EqualFold(filepath.Base(vmsDir), "vms") ||
		!strings.EqualFold(filepath.Base(ctlDir), "reims-ctl") ||
		!strings.EqualFold(filepath.Base(dataDir), "data") {
		return "", false
	}
	return leaf, true
}

func samePathString(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func hasVMConfig(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "vm.toml"))
	return err == nil && !info.IsDir()
}

func isExistingDir(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// vmSystemDisk mirrors reims-ctl's Vm::disk, which resolves relative paths
// against the registered VM directory.
func vmSystemDisk(dir string) (string, error) {
	raw, err := readVMMetadata(filepath.Join(dir, "vm.toml"))
	if err != nil {
		return "", err
	}
	var vm struct {
		Disk string `toml:"disk"`
	}
	if err := toml.Unmarshal(raw, &vm); err != nil {
		return "", err
	}
	if strings.TrimSpace(vm.Disk) == "" {
		return "", fmt.Errorf("VM config in %s has no system disk", dir)
	}
	if IsWindowsRawDevicePath(vm.Disk) {
		return absoluteDiskPath(vm.Disk), nil
	}
	if filepath.IsAbs(vm.Disk) {
		return filepath.Clean(vm.Disk), nil
	}
	return filepath.Join(dir, vm.Disk), nil
}
