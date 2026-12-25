// Package applevz adapts the native Apple virtualization runner as a hosted driver.
package applevz

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	ID     = "builtin.driver.apple-vz"
	VMRoot = "apple-vz"
)

// RestoreImage is metadata from the framework, not an installer or a user URL.
type RestoreImage struct {
	Version string `json:"version"`
	Build   string `json:"build"`
	URL     string `json:"url,omitempty"`
}

// ErrRestoreCatalogUnsupported distinguishes old runners from network failure.
var ErrRestoreCatalogUnsupported = errors.New("this Nivfold build does not support restore image downloads")

// Options selects the current application data root and a trusted runner. An
// empty RunnerPath looks only alongside the current executable, never in PATH.
type Options struct {
	DataRoot   func() string
	RunnerPath string
	verify     func(context.Context, string) error
}

// Driver is independent of the Windows runtime and owns no host-side VM process API.
type Driver struct{ opts Options }

var (
	_ driver.Driver       = (*Driver)(nil)
	_ driver.LogDriver    = (*Driver)(nil)
	_ driver.WindowDriver = (*Driver)(nil)
)

func New(opts Options) *Driver { return &Driver{opts: opts} }

func (*Driver) ID() string { return ID }

func (*Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "macOS（Apple 虚拟化）", EnUS: "macOS (Apple virtualization)"}
}

func (*Driver) RuntimeKind() string     { return "external" }
func (*Driver) RuntimeAPIRange() string { return "" }
func (*Driver) Capabilities() []string  { return []string{driver.CapHosted, driver.CapWindow} }

// Inventory lists registered instances even when the native driver is inactive.
func Inventory(dataRoot string) ([]driver.VMInfo, error) {
	d := New(Options{DataRoot: func() string { return dataRoot }})
	return d.List(context.Background())
}

func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	root, err := d.root(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := make([]driver.VMInfo, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || !validName(entry.Name()) {
			continue
		}
		vm := instance{dir: filepath.Join(root, entry.Name()), name: entry.Name()}
		if !vm.owned() {
			continue
		}
		out = append(out, d.info(vm))
	}
	return out, nil
}

func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return driver.VMInfo{}, err
	}
	vm, err := d.find(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	return d.info(vm), nil
}

func (d *Driver) info(vm instance) driver.VMInfo {
	info := driver.VMInfo{
		Name: vm.name, DriverID: ID, DriverName: d.DisplayName().EnUS,
		Directory: vm.dir, Capabilities: d.Capabilities(), Network: true,
		GuestOS: &driver.GuestOSInfo{Family: driver.GuestFamilyMacOS, Arch: "arm64"},
		State:   "broken", Phase: driver.PhaseNormal,
		DriverData: map[string]any{"serial_log": false},
	}
	cfg, err := vm.config()
	if err != nil {
		return info
	}
	info.Name, info.CPUs, info.Memory = cfg.Name, cfg.CPUs, formatMemory(cfg.MemoryMiB)
	info.DiskSummary = fmt.Sprintf("%d GiB", cfg.DiskGiB)
	info.DriverData["cpus"], info.DriverData["memory"] = cfg.CPUs, info.Memory
	if vm.installed() == nil {
		info.DiskPath = vm.path(machineDirectory, "disk.img")
		info.State = "stopped"
	}
	if status, err := vm.status(); err == nil {
		switch status.State {
		case "installing":
			info.State, info.Phase = "starting", driver.PhaseInstaller
		case "starting", "running", "stopping":
			info.State = status.State
		}
	} else {
		info.State = "broken"
	}
	return info
}

func (d *Driver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	if serial {
		return "", errors.ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	vm, err := d.find(name)
	if err != nil {
		return "", err
	}
	return vm.logTail(128 << 10)
}
