package vm

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Only the lifecycle owner may replace or remove a state file. In particular,
// a stale read must never delete a newer launch's atomic replacement.
type fyRunState struct {
	PID       int   `json:"pid"`
	CreatedAt int64 `json:"created_at"`
	Headless  bool  `json:"headless"`
}

func readProcessRecord(dir, name string) []byte {
	const limit = 64 << 10
	f, err := os.OpenInRoot(dir, name)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil
	}
	return data
}

func matchesImage(pid int, image string) bool {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return false
	}
	path, err := journal.NormalizedImagePath(uint32(pid))
	if runtime.GOOS == "linux" {
		image = strings.TrimSuffix(image, ".exe")
	}
	return err == nil && strings.EqualFold(filepath.Base(path), image)
}

// resolveProcess supplements driver observations for managed x86 macOS VMs.
// Other drivers own their PID lifecycle, including the broker's job trees.
func resolveProcess(vm driver.VMListItem) (driver.VMListItem, string) {
	return resolveProcessWith(vm, journal.ProcessAliveCheck, matchesImage)
}

func resolveProcessWith(
	vm driver.VMListItem,
	checkAlive func(uint32, int64) (bool, error),
	checkImage func(int, string) bool,
) (driver.VMListItem, string) {
	pid := vm.RunningPID()
	if driver.NewVMRef(vm.DriverID, vm.Name).DriverID != driver.BuiltinReimsMacOSDriverID {
		if checkImage(pid, FyRunImage) {
			return vm, FyRunImage
		}
		return vm, QEMUImage
	}
	if vm.Dir == "" || driver.IsHosted(vm.Capabilities) || (vm.State != "running" && vm.State != "stopped") {
		return vm, QEMUImage
	}
	var st fyRunState
	if raw := readProcessRecord(vm.Dir, "fyrun.state.json"); len(raw) != 0 {
		indeterminate := false
		if json.Unmarshal(raw, &st) == nil && st.CreatedAt > 0 && (pid == 0 || pid == st.PID) && checkImage(st.PID, FyRunImage) {
			alive, err := checkAlive(uint32(st.PID), st.CreatedAt)
			if err == nil && alive {
				vm.State, vm.PID, vm.Headless = "running", &st.PID, st.Headless
				return vm, FyRunImage
			}
			if err != nil {
				indeterminate = true
			}
		}
		if indeterminate {
			if pid > 0 && (st.PID == pid || checkImage(pid, FyRunImage)) {
				return vm, FyRunImage
			}
			return vm, QEMUImage
		}
		if pid > 0 && (st.PID == pid || checkImage(pid, FyRunImage)) && !checkImage(pid, QEMUImage) {
			vm.State, vm.PID, vm.Headless = "stopped", nil, false
			pid = 0
		}
	}
	if pid == 0 {
		raw := readProcessRecord(vm.Dir, "qemu.pid")
		if qpid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && checkImage(qpid, QEMUImage) {
			vm.State, vm.PID = "running", &qpid
		}
	}
	return vm, QEMUImage
}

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
