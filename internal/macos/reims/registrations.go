package reims

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/pelletier/go-toml/v2"
)

// ListRegisteredVMs reads the existing reims-ctl registry, including custom
// directories, without loading a runtime or changing the registry.
// Format: reims-vgpu 3731afd, crates/reims-ctl/src/vm.rs:974-1002.
func ListRegisteredVMs(dataRoot string) ([]driver.VMInfo, error) {
	dir, overridden := os.LookupEnv("REIMS_CTL_CONFIG_DIR")
	if !overridden {
		dir = filepath.Join((&config.Config{DataRoot: dataRoot}).XDGConfigDir(), "reims-ctl")
	}
	path := filepath.Join(dir, "vms.toml")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var registry struct {
		VMs []struct {
			Name string `toml:"name"`
			Dir  string `toml:"dir"`
		} `toml:"vm"`
	}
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
