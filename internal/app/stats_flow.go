package app

import (
	"context"
	"runtime"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

// VMStats provides lightweight real-time resource telemetry for the VM detail header.
type VMStats struct {
	Name                 string  `json:"name"`
	Running              bool    `json:"running"`
	WindowFullscreen     bool    `json:"window_fullscreen,omitempty"`
	PID                  int     `json:"pid,omitempty"`
	CPUPercent           float64 `json:"cpu_percent"`
	MemoryRSSBytes       uint64  `json:"memory_rss_bytes"`
	MemoryPrivateBytes   uint64  `json:"memory_private_bytes"`
	DiskActualBytes      uint64  `json:"disk_actual_bytes"`
	DiskVirtualBytes     uint64  `json:"disk_virtual_bytes"`
	DiskFormat           string  `json:"disk_format,omitempty"`
	DiskExtendedL2       bool    `json:"disk_extended_l2,omitempty"`
	DiskSnapshotCount    uint32  `json:"disk_snapshot_count,omitempty"`
	DiskBackingDepth     int     `json:"disk_backing_depth,omitempty"`
	DiskBackingBroken    bool    `json:"disk_backing_broken,omitempty"`
	DiskBackingDepthWarn bool    `json:"disk_backing_depth_warn,omitempty"`
	UptimeSeconds        int64   `json:"uptime_seconds"`

	GuestToolsConnected        bool   `json:"guest_tools_connected"`
	GuestToolsMountMode        string `json:"guest_tools_mount_mode,omitempty"`
	GuestToolsDropAccessDenied bool   `json:"guest_tools_drop_access_denied"`
	GuestToolsAgentVersion     int    `json:"guest_tools_agent_version,omitempty"`
	GuestToolsSleepGuard       bool   `json:"guest_tools_sleep_guard"`
}

// GetVMStats samples host-side process and disk telemetry through the owning driver.
func (a *App) GetVMStats(driverID, name string) (VMStats, error) {
	a.mu.Lock()
	if _, err := lifecycleLocked(a); err != nil {
		a.mu.Unlock()
		return VMStats{Name: name}, err
	}
	key, observed := inventoryKeyLocked(a), a.vm.observed.Order
	var row driver.VMListItem
	if a.vm.pollFresh() && a.vm.lastVMListErr == nil {
		if driverID != "" && a.vm.live != nil {
			row = a.vm.live[vmKeyForDriver(driverID, name)]
		} else {
			row, _ = vmsvc.FindListed(a.vm.lastVMs, driverID, name)
		}
	}
	detail, hit := a.vm.details.Reserve(key, row)
	a.mu.Unlock()
	ticket := detail
	if !hit {
		value, err := detail.Load(context.Background(), driverID, name)
		if err != nil {
			return VMStats{Name: name}, err
		}
		detail = &value
	}
	vm, du := detail.Info, detail.Usage()
	a.mu.Lock()
	valid := key == inventoryKeyLocked(a) && (row.Name != "" || observed == a.vm.observed.Order) && a.vm.details.Publish(ticket, detail)
	a.mu.Unlock()
	if !valid {
		return VMStats{Name: name}, context.Canceled
	}
	ref := vm.Ref()
	stats := VMStats{
		Name: vm.Name, Running: vm.State == "running",
		DiskActualBytes: du.ActualBytes, DiskVirtualBytes: du.VirtualBytes,
		DiskFormat: du.Format, DiskExtendedL2: du.ExtendedL2, DiskSnapshotCount: du.SnapshotCount,
		DiskBackingDepth: du.BackingDepth, DiskBackingBroken: du.BackingBroken,
		DiskBackingDepthWarn: du.BackingDepth >= host.BackingChainWarnDepth || du.BackingBroken,
	}
	if vm.PID != nil {
		stats.PID = *vm.PID
	}
	pid := stats.PID
	hosted := driver.IsHosted(vm.Capabilities)
	var pids []uint32
	if !hosted {
		pids = a.vmProcesses().PIDs(ref, pid)
	}
	if stats.Running && !hosted && (pid > 0 || len(pids) > 0) {
		if len(pids) > 0 {
			stats.WindowFullscreen = host.IsProcessTreeWindowFullscreen(pids)
		}
		samplePID := pid
		if samplePID <= 0 {
			samplePID = int(pids[0])
		}
		if sample, err := host.SampleProcessStats(samplePID); err == nil {
			a.mu.Lock()
			prev := a.vm.procSamples[ref.Key()]
			if a.vm.procSamples == nil {
				a.vm.procSamples = make(map[string]host.ProcessSample)
			}
			a.vm.procSamples[ref.Key()] = sample
			a.mu.Unlock()
			stats.CPUPercent = host.ComputeCPUPercent(prev, sample, runtime.NumCPU())
			stats.MemoryRSSBytes = sample.WorkingSet
			stats.MemoryPrivateBytes = sample.PrivateBytes
			if !sample.CreatedAt.IsZero() {
				if sec := int64(time.Since(sample.CreatedAt).Seconds()); sec > 0 {
					stats.UptimeSeconds = sec
				}
			}
		}
	} else {
		a.mu.Lock()
		delete(a.vm.procSamples, ref.Key())
		a.mu.Unlock()
	}
	if ref.DriverID == driver.BuiltinReimsMacOSDriverID {
		a.mu.Lock()
		srv := a.guestTools
		a.mu.Unlock()
		if srv != nil {
			st := srv.Status(vm.Name, 15*time.Second)
			stats.GuestToolsConnected = st.Connected
			stats.GuestToolsMountMode = st.MountMode
			stats.GuestToolsDropAccessDenied = st.DropMountDenied
			stats.GuestToolsAgentVersion = st.AgentVersion
			stats.GuestToolsSleepGuard = st.SleepActive
		}
	}
	return stats, nil
}
