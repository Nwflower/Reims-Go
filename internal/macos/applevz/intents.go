package applevz

import (
	"fmt"

	"github.com/Nwflower/reims-go/internal/driver"
)

// The hook bus has already applied any authorized veto. Unsupported launch
// changes and diagnostics from observers cannot veto Apple VZ startup.
func reportStartIntents(req driver.StartRequest) {
	if req.Stderr == nil {
		return
	}
	for _, in := range req.Intents {
		if len(in.Args)+len(in.Env)+len(in.ClearKeys)+len(in.PostStart)+len(in.PortForwards) > 0 {
			fmt.Fprintf(req.Stderr, "plugin %q requested startup changes unsupported by Apple virtualization\n", in.PluginID)
		}
		for _, warning := range in.Warnings {
			fmt.Fprintln(req.Stderr, warning)
		}
	}
}
