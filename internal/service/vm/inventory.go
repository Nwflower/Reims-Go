package vm

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
)

const (
	PollBusy   = 2 * time.Second
	PollSteady = 10 * time.Second
)

// InventoryInterval only relaxes reconciliation for a known idle inventory.
// Hosted drivers may report a running VM without a host PID.
func InventoryInterval(vms []driver.VMListItem, listErr error, transitioning, fullCoverage bool) time.Duration {
	if transitioning {
		return PollBusy
	}
	if !fullCoverage || listErr != nil {
		return PollSteady
	}
	for _, vm := range vms {
		if vm.State != "stopped" && vm.State != "suspended" {
			return PollSteady
		}
	}
	return 30 * time.Second
}

// CanSuspendMacOS is a summary for older clients. Per-VM actions must
// consult the selected VM's own capabilities.
func CanSuspendMacOS(vms []driver.VMListItem) bool {
	for _, vm := range vms {
		if vm.DriverID == driver.BuiltinReimsMacOSDriverID && driver.HasCapability(vm.Capabilities, driver.CapSuspend) {
			return true
		}
	}
	return false
}

// CloseTarget requires the exact driver as well as the VM name. Older
// callbacks carried bare names and were only issued by the x86 driver.
func CloseTarget(rows []driver.VMListItem, name string) (driver.VMRef, int) {
	ref, ok := driver.ParseVMRef(name)
	if !ok {
		ref = driver.NewVMRef("", name)
	}
	if ref.DriverID == driver.BuiltinReimsMacOSDriverID || ref.DriverID == driver.BuiltinFyRunArm64DriverID {
		for _, row := range rows {
			if driver.NewVMRef(row.DriverID, row.Name) == ref && !row.Headless {
				return ref, row.RunningPID()
			}
		}
	}
	return ref, 0
}

// ListItems keeps partial inventory and its enumeration error together.
func ListItems(ctx context.Context, svc *lifecycle.Service) ([]driver.VMListItem, error) {
	vms, err := svc.List(ctx)
	out := make([]driver.VMListItem, 0, len(vms))
	for _, vm := range vms {
		out = append(out, driver.VMListItem{
			Name: vm.Name, DriverID: vm.DriverID, Dir: vm.Directory, PID: vm.PID, State: vm.State, Headless: vm.Headless,
			Capabilities: vm.Capabilities, GuestOS: vm.GuestOS, Phase: vm.Phase, Ready: vm.Ready, Endpoints: vm.Endpoints,
		})
	}
	return out, err
}

// AppendPollSignature tracks visible state changes even when power is unchanged.
func AppendPollSignature(sig *strings.Builder, key, transition string, vm driver.VMListItem) {
	fmt.Fprintf(sig, "%s:%s:%t:%s:%s:%s:%s:%t:%t;", key, vm.State, vm.Headless, transition, vm.Phase, readyToken(vm.Ready), endpointSignature(vm.Endpoints),
		driver.HasCapability(vm.Capabilities, driver.CapSuspend), driver.HasCapability(vm.Capabilities, driver.CapResume))
}

// readyToken and endpointSignature fold a VM's readiness and endpoints into
// the poll signature, so the UI refreshes when a driver flips them.
func readyToken(ready *bool) string {
	switch {
	case ready == nil:
		return "?"
	case *ready:
		return "1"
	default:
		return "0"
	}
}

func endpointSignature(eps []driver.VMEndpoint) string {
	var b strings.Builder
	for _, ep := range eps {
		fmt.Fprintf(&b, "%s/%t,", ep.Kind, ep.Ready)
	}
	return b.String()
}

// TransitionDone reports whether a VM now in state has finished transition.
func TransitionDone(transition, state string) bool {
	switch transition {
	case "starting", "resuming":
		return state == "running"
	case "stopping":
		return state == "stopped"
	case "suspending":
		return state == "suspended" || state == "stopped"
	}
	return false
}

func TrayTooltip(loc i18n.Locale, vms []driver.VMListItem) string {
	running := 0
	for _, vm := range vms {
		if vm.State == "running" {
			running++
		}
	}
	if running == 0 {
		return "Reims-Go"
	}
	return i18n.M(i18n.EffectiveLocale(loc), "tray.running", i18n.Vars{"count": running})
}

// PhaseChanges indexes the current inventory independently of prior observations.
// A missing key also covers grants issued before the very first inventory.
type PhaseChanges struct {
	Current  map[string]string
	Events   []map[string]any
	reasons  map[string]string
	starting map[string]bool
}

func ComparePhases(rows []driver.VMListItem, previous, transitions map[string]string) PhaseChanges {
	p := PhaseChanges{Current: make(map[string]string, len(rows)), reasons: map[string]string{}, starting: map[string]bool{}}
	for key, tr := range transitions {
		if tr == "starting" || tr == "resuming" {
			p.starting[key] = true
		}
	}
	for _, vm := range rows {
		key := driver.NewVMRef(vm.DriverID, vm.Name).Key()
		phase := strings.TrimSpace(vm.Phase)
		if phase == "" {
			phase = driver.PhaseNormal
		}
		p.Current[key] = phase
		prev, known := previous[key]
		if known && prev != phase {
			p.Events = append(p.Events, map[string]any{"vm": key, "driver_id": vm.DriverID, "name": vm.Name, "from": prev, "to": phase})
			if prev == driver.PhaseInstaller || prev == driver.PhaseRecovery {
				p.reasons[key] = "left_protected_phase"
			}
		}
		if !p.starting[key] && (vm.State == "stopped" || vm.State == "suspended" || vm.State == "broken" || known && prev != phase && vm.State != "running") {
			p.reasons[key] = "vm_stopped"
		}
	}
	return p
}

func (p PhaseChanges) RevokeReason(key string) string {
	if _, ok := p.Current[key]; !ok && !p.starting[key] {
		return "vm_removed"
	}
	return p.reasons[key]
}
