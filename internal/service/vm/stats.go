package vm

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// DetailCache is guarded by the inventory owner's lock. A miss installs a
// reservation so neither an invalidation nor a newer read can be undone by I/O.
type DetailCache map[string]*Detail

type Detail struct {
	source                InventoryKey
	row                   driver.VMListItem
	pid                   int
	loaded                time.Time
	Info                  driver.VMInfo
	ProcessLog, SerialLog string
	disk                  *diskCache
}

func (d *Detail) matches(vm driver.VMListItem) bool {
	return vm.Dir == d.row.Dir && vm.State == d.row.State && processID(vm.PID) == d.pid && slices.Equal(vm.Capabilities, d.row.Capabilities)
}

func processID(pid *int) int {
	if pid != nil {
		return *pid
	}
	return 0
}

func (c DetailCache) Reconcile(live map[string]driver.VMListItem) {
	for key, d := range c {
		if vm, ok := live[key]; !ok || !d.matches(vm) {
			delete(c, key)
		}
	}
}

// With an unqualified name, preserve the router's ambiguity checks.
func FindListed(rows []driver.VMListItem, id, name string) (driver.VMListItem, bool) {
	var found driver.VMListItem
	for _, vm := range rows {
		if id != "" {
			if driver.NewVMRef(vm.DriverID, vm.Name) == driver.NewVMRef(id, name) {
				return vm, true
			}
		} else if strings.EqualFold(vm.Name, name) {
			if found.Name != "" {
				return driver.VMListItem{}, false
			}
			found = vm
		}
	}
	return found, found.Name != ""
}

func (c *DetailCache) Reserve(source InventoryKey, vm driver.VMListItem) (*Detail, bool) {
	if vm.Name == "" {
		return &Detail{source: source}, false
	}
	key := driver.NewVMRef(vm.DriverID, vm.Name).Key()
	if d := (*c)[key]; d != nil && d.source == source && d.matches(vm) && !d.loaded.IsZero() && time.Since(d.loaded) < 2*time.Minute {
		return d, true
	}
	if *c == nil {
		*c = make(DetailCache)
	}
	d := &Detail{source: source, row: vm, pid: processID(vm.PID)}
	(*c)[key] = d
	return d, false
}

// Load runs without the inventory lock. Only publish the completed value.
func (d *Detail) Load(ctx context.Context, id, name string) (Detail, error) {
	row := d.row
	if row.Name != "" {
		id, name = row.DriverID, row.Name
	}
	_, vm, err := d.source.Service.Resolve(ctx, id, name)
	if err != nil {
		return Detail{}, err
	}
	result := *d
	if row.Name != "" {
		vm.State, vm.Directory = row.State, row.Dir
		if row.PID != nil || row.State != "running" {
			vm.PID = row.PID
		}
		if len(row.Capabilities) > 0 {
			vm.Capabilities = row.Capabilities
		}
	}
	live, image := resolveProcess(driver.VMListItem{
		Name: vm.Name, DriverID: vm.DriverID, Dir: vm.Directory, State: vm.State,
		PID: vm.PID, Headless: vm.Headless, Capabilities: vm.Capabilities,
	})
	result.Info = driver.VMInfo{
		Name: vm.Name, DriverID: vm.DriverID, State: live.State, Directory: vm.Directory,
		PID: live.PID, Headless: live.Headless, Capabilities: vm.Capabilities, DiskPath: vm.DiskPath,
	}
	result.ProcessLog, result.SerialLog = processLogs(vm.Directory, image)
	result.loaded = time.Now()
	result.disk = &diskCache{}
	return result, nil
}

// Use fixed paths under this VM, never a path supplied in a PID record.
func processLogs(dir, image string) (string, string) {
	if dir == "" {
		return "", ""
	}
	useFyRun := image == FyRunImage
	if !useFyRun {
		if fyInfo, err := os.Stat(filepath.Join(dir, "logs", "fyrun.log")); err == nil && fyInfo.Mode().IsRegular() {
			if qInfo, qerr := os.Stat(filepath.Join(dir, "logs", "qemu.log")); qerr != nil || !fyInfo.ModTime().Before(qInfo.ModTime()) {
				useFyRun = true
			}
		}
	}
	process, serial := "qemu.log", "serial.log"
	if useFyRun {
		process, serial = "fyrun.log", "fyrun-serial.log"
	}
	return filepath.Join(dir, "logs", process), filepath.Join(dir, "logs", serial)
}

func (c DetailCache) Publish(ticket, value *Detail) bool {
	if ticket.row.Name == "" {
		return true
	}
	key := value.Info.Ref().Key()
	if c[key] != ticket {
		return false
	}
	c[key] = value
	return true
}

// Disk reads are independent of Show and never hold the inventory lock.
type diskCache struct {
	mu    sync.Mutex
	info  os.FileInfo
	usage host.DiskUsage
}

func (d *Detail) Usage() host.DiskUsage {
	path := d.Info.DiskPath
	if path == "" {
		return host.DiskUsage{}
	}
	if host.IsWindowsRawDevicePath(path) {
		return host.DiskUsage{Path: path, Format: "raw"}
	}
	c := d.disk
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := os.Stat(path)
	if err != nil {
		c.info = nil
		return host.DiskUsage{}
	}
	if c.info != nil && st.Size() == c.info.Size() && st.ModTime().Equal(c.info.ModTime()) {
		return c.usage
	}
	c.info = nil
	usage, err := host.InspectDiskUsage(path)
	// InspectDiskUsage falls back to raw on an unreadable header. Only
	// trust that format for disks explicitly identified as raw.
	if err == nil && !usage.BackingBroken && (usage.Format != "raw" || strings.EqualFold(filepath.Ext(path), ".raw")) {
		c.info, c.usage = st, usage
	}
	return usage
}
