package vm

import (
	"context"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
)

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
	fmt.Fprintf(sig, "%s:%s:%t:%s:%s:%s:%s;", key, vm.State, vm.Headless, transition, vm.Phase, readyToken(vm.Ready), endpointSignature(vm.Endpoints))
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
