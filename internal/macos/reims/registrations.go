package reims

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/pelletier/go-toml/v2"
)

// ListRegisteredVMs reads the existing reims-ctl registry, including custom
// directories, without loading a runtime or changing the registry.
// Format: reims-vgpu 3731afd, crates/reims-ctl/src/vm.rs:974-1002.
func ListRegisteredVMs(dataRoot string) ([]driver.VMInfo, error) {
	return readRegisteredVMs(registryDirForDataRoot(dataRoot))
}

func registryDirForDataRoot(dataRoot string) string {
	if dir := strings.TrimSpace(os.Getenv("REIMS_CTL_CONFIG_DIR")); dir != "" {
		return dir
	}
	return filepath.Join((&config.Config{DataRoot: dataRoot}).XDGConfigDir(), "reims-ctl")
}

type registeredVMEntry struct {
	Name string `toml:"name"`
	Dir  string `toml:"dir"`
}

type registeredVMRegistry struct {
	VMs []registeredVMEntry `toml:"vm"`
}

func readRegisteredVMs(dir string) ([]driver.VMInfo, error) {
	path := filepath.Join(dir, "vms.toml")
	raw, err := readVMMetadata(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var registry registeredVMRegistry
	if err := toml.Unmarshal(raw, &registry); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	vms := make([]driver.VMInfo, 0, len(registry.VMs))
	for _, entry := range registry.VMs {
		if entry.Name == "" || entry.Dir == "" {
			return nil, fmt.Errorf("incomplete VM registration in %s", path)
		}
		vms = append(vms, driver.VMInfo{
			Name:      entry.Name,
			Directory: filepath.Clean(entry.Dir),
		})
	}
	return vms, nil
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

	path := filepath.Join(registryDir, "vms.toml")
	raw, err := readVMMetadata(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// Preserve fields written by other versions of reims-ctl.
	var registry map[string]any
	if err := toml.Unmarshal(raw, &registry); err != nil {
		return 0, fmt.Errorf("parse %s: %w", path, err)
	}
	entries, ok := registry["vm"].([]any)
	if !ok && registry["vm"] != nil {
		return 0, fmt.Errorf("invalid VM entries in %s", path)
	}

	defaultVMsDir := filepath.Join((&config.Config{DataRoot: dataRoot}).XDGDataDir(), "reims-ctl", "vms")
	updated := 0
	for _, value := range entries {
		entry, ok := value.(map[string]any)
		if !ok {
			return 0, fmt.Errorf("invalid VM entry in %s", path)
		}
		name, nameOK := entry["name"].(string)
		dir, dirOK := entry["dir"].(string)
		if (!nameOK && entry["name"] != nil) || (!dirOK && entry["dir"] != nil) {
			return 0, fmt.Errorf("invalid VM name or directory in %s", path)
		}
		if name == "" || strings.TrimSpace(dir) == "" {
			continue
		}
		cleanDir := filepath.Clean(dir)
		nextDir, ok := relocatedVMDir(name, cleanDir, dataRoot, previousDataRoot, defaultVMsDir)
		if !ok || samePathString(cleanDir, nextDir) {
			continue
		}
		entry["dir"] = nextDir
		updated++
	}
	if updated == 0 {
		return 0, nil
	}
	encoded, err := toml.Marshal(registry)
	if err != nil {
		return 0, fmt.Errorf("encode %s: %w", path, err)
	}
	if err := writeFileAtomic(path, encoded, 0o644); err != nil {
		return 0, fmt.Errorf("write %s: %w", path, err)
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

type vmOwnedFilesConfig struct {
	Disk         string `toml:"disk"`
	OpenCore     string `toml:"opencore"`
	FirmwareCode string `toml:"firmware_code"`
	FirmwareVars string `toml:"firmware_vars"`
	Installer    string `toml:"installer"`
	Q35          *struct {
		OpenCore     string `toml:"opencore"`
		FirmwareCode string `toml:"firmware_code"`
		FirmwareVars string `toml:"firmware_vars"`
		Installer    string `toml:"installer"`
	} `toml:"q35"`
	Vmapple *struct {
		Aux string `toml:"aux"`
	} `toml:"vmapple"`
}

func resolveVMConfigPath(dir, raw string) string {
	if raw == "" {
		return ""
	}
	if IsWindowsRawDevicePath(raw) {
		return strings.TrimRight(strings.ReplaceAll(raw, "/", `\`), `\`)
	}
	p := filepath.FromSlash(raw)
	if filepath.IsAbs(p) {
		return p
	}
	if filepath.Separator == '\\' && strings.HasPrefix(p, `\`) {
		if vol := filepath.VolumeName(dir); vol != "" {
			return vol + p
		}
		return p
	}
	return strings.TrimRight(dir, string(filepath.Separator)) + string(filepath.Separator) + p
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
	if vm.Disk == "" {
		return "", fmt.Errorf("VM config in %s has no system disk", dir)
	}
	return canonicalPath(resolveVMConfigPath(dir, vm.Disk)), nil
}

// vmOwnedFiles mirrors reims-ctl's Vm::files (crates/reims-ctl/src/vm.rs),
// returning all configured paths used by the VM (system disk, OpenCore,
// firmware code/vars, installer media, and vmapple auxiliary files).
func vmOwnedFiles(dir string) []string {
	raw, err := readVMMetadata(filepath.Join(dir, "vm.toml"))
	if err != nil {
		return nil
	}
	var cfg vmOwnedFilesConfig
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil
	}
	var files []string
	add := func(rawPath string) {
		if resolved := resolveVMConfigPath(dir, rawPath); resolved != "" {
			files = append(files, resolved)
		}
	}
	add(cfg.Disk)
	add(cfg.OpenCore)
	add(cfg.FirmwareCode)
	add(cfg.FirmwareVars)
	add(cfg.Installer)
	if cfg.Q35 != nil {
		add(cfg.Q35.OpenCore)
		add(cfg.Q35.FirmwareCode)
		add(cfg.Q35.FirmwareVars)
		add(cfg.Q35.Installer)
	}
	if cfg.Vmapple != nil {
		auxRaw := cfg.Vmapple.Aux
		if auxRaw == "" {
			auxRaw = "aux.img"
		}
		if aux := resolveVMConfigPath(dir, auxRaw); aux != "" {
			trimmed := aux + ".trimmed"
			parentEnd := strings.LastIndexByte(trimmed, filepath.Separator)
			files = append(files, aux, trimmed, trimmed[:parentEnd+1]+"config.cpio")
		}
	}
	return files
}
