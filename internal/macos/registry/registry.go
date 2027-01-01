// Package registry owns the VM registry and configuration files shared by
// native operations and the portable runtime.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/pelletier/go-toml/v2"
)

func Dir(dataRoot string) string {
	if dir := strings.TrimSpace(os.Getenv("REIMS_CTL_CONFIG_DIR")); dir != "" {
		return dir
	}
	return filepath.Join((&config.Config{DataRoot: dataRoot}).XDGConfigDir(), "reims-ctl")
}

func DataDir(cfg *config.Config) string {
	if dir := strings.TrimSpace(os.Getenv("REIMS_CTL_DATA_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(cfg.XDGDataDir(), "reims-ctl")
}

type Entry struct {
	Name string `toml:"name"`
	Dir  string `toml:"dir"`
}
type Registry struct {
	VMs []Entry `toml:"vm"`
}

func Read(dir string, readFile func(string) ([]byte, error)) ([]driver.VMInfo, error) {
	path := filepath.Join(dir, "vms.toml")
	raw, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var reg Registry
	if err := toml.Unmarshal(raw, &reg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	vms := make([]driver.VMInfo, 0, len(reg.VMs))
	for _, v := range reg.VMs {
		if v.Name == "" || v.Dir == "" {
			return nil, fmt.Errorf("incomplete VM registration in %s", path)
		}
		vms = append(vms, driver.VMInfo{Name: v.Name, Directory: filepath.Clean(v.Dir)})
	}
	return vms, nil
}

// StoppedInventory handles complete, idle Q35 registries. A PID file may be
// stale or reused, and an interrupted restore may be in progress. Only the
// runtime knows how to resolve these cases, including phase and headless mode.
func StoppedInventory(ctx context.Context, dir string, readFile func(string) ([]byte, error)) ([]driver.VMListItem, bool) {
	if dir == "" {
		return nil, false
	}
	vms, err := Read(dir, readFile)
	if err != nil || len(vms) == 0 {
		return nil, false
	}
	items := make([]driver.VMListItem, 0, len(vms))
	for _, vm := range vms {
		if ctx.Err() != nil || !filepath.IsAbs(vm.Directory) {
			return nil, false
		}
		raw, err := readFile(filepath.Join(vm.Directory, "vm.toml"))
		var config struct {
			Name, Profile, Disk string
			Q35                 *struct{ OpenCore string }
		}
		if err != nil || toml.Unmarshal(raw, &config) != nil || config.Name != vm.Name || config.Profile != "q35-x86_64" || config.Disk == "" || config.Q35 == nil || config.Q35.OpenCore == "" {
			return nil, false
		}
		for _, file := range []string{config.Disk, config.Q35.OpenCore} {
			if !filepath.IsAbs(file) {
				file = filepath.Join(vm.Directory, file)
			}
			if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
				return nil, false
			}
		}
		for _, marker := range []string{"qemu.pid", ".reims-go-resume.json", ".reims-ctl-creating", "suspend.vmstate", "suspend.json", "suspended", "suspended.part"} {
			if _, err := os.Lstat(filepath.Join(vm.Directory, marker)); !os.IsNotExist(err) {
				return nil, false
			}
		}
		items = append(items, driver.VMListItem{Name: vm.Name, Dir: vm.Directory, State: "stopped"})
	}
	return items, true
}

// ReadLog reads a bounded tail from the portable runtime's logs directory.
// os.Root keeps symlinks in an imported VM from escaping the VM directory.
func ReadLog(dir string, serial bool) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name := "logs/qemu.log"
	if serial {
		name = "logs/serial.log"
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("invalid VM log")
	}
	const limit = 4 << 20
	raw, err := io.ReadAll(io.NewSectionReader(f, max(0, st.Size()-limit), limit))
	return string(raw), err
}
