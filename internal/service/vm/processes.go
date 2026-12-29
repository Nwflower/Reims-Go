package vm

import (
	"fmt"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Processes groups VM process operations against one broker snapshot.
// A nil broker falls back to the driver-reported root PID.
type Processes struct {
	Broker *plugin.Broker
}

// Managed reports whether the host spawned a still-running process tree
// for the VM on a driver's behalf; the broker's job watches that tree.
func (p Processes) Managed(driverID, name string) bool {
	br := p.Broker
	return br != nil && driverID != "" && br.IsManagedVMRunning(driverID, name)
}

// PIDs lists every process of a VM: the whole job tree when the host
// spawned it for a driver, else only rootPID.
func (p Processes) PIDs(ref driver.VMRef, rootPID int) []uint32 {
	if br := p.Broker; br != nil {
		if pids := br.ManagedVMPIDs(ref.DriverID, ref.Name); len(pids) > 0 {
			return pids
		}
	}
	if rootPID > 0 {
		return []uint32{uint32(rootPID)}
	}
	return nil
}

// ApplyAffinity applies the VM's saved CPU affinity. A VM the host spawned in
// a per-VM job is limited through the job, so children the launcher starts
// later are covered; other VMs are pinned by PID.
func (p Processes) ApplyAffinity(loc i18n.Locale, rep host.Report, ref driver.VMRef, vmDir string, globalAutoPin bool, pid, vcpus int, force bool) (string, error) {
	br := p.Broker
	if br == nil || !br.IsManagedVMRunning(ref.DriverID, ref.Name) {
		return vmstart.ApplyVMAffinity(loc, rep, vmDir, globalAutoPin, pid, vcpus, force)
	}
	res := vmstart.ResolveVMAffinity(vmstart.ReadVMAffinity(vmDir), globalAutoPin, rep, vcpus)
	if res.DisableEcoQoS {
		for _, p := range br.ManagedVMPIDs(ref.DriverID, ref.Name) {
			_ = host.DisableProcessPowerThrottling(p)
		}
	}
	if !res.ShouldPin && !force {
		return "", nil
	}
	mask := res.Mask
	if res.EffectiveMode == vmstart.AffinityAll {
		mask = 0 // lift the job's limit
	}
	if err := br.SetManagedVMAffinity(ref.DriverID, ref.Name, mask); err != nil {
		return fmt.Sprintf("[CPU] Warning: CPU affinity update failed for %s (mask 0x%X): %v", ref.Name, mask, err), err
	}
	return fmt.Sprintf("[CPU] Limited %s and its child processes to %d host CPUs (mask %s)", ref.Name, len(res.CPUs), res.MaskHex), nil
}
