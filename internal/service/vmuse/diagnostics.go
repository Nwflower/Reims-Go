package vmuse

import "github.com/Nwflower/reims-go/pkg/pluginproto"

const ProtocolVersion = 1

func Capabilities() []string {
	return []string{"screenshot_jpeg", "screenshot_png", "screenshot_region_max_edge", "console_held_release", "vmuse_trace_v1", "vmuse_diagnostics_v1", "console_batch_v1", "screenshot_diff_v1", "host_cancel_v1"}
}

func (r *Recorder) Diagnostics(root *Root, pluginID, hostVersion, apiVersion string, generation uint64, bridgeActive bool) pluginproto.VMUseDiagnostics {
	return pluginproto.VMUseDiagnostics{
		HostVersion: hostVersion, PluginAPIVersion: apiVersion, ProtocolVersion: ProtocolVersion,
		Capabilities: Capabilities(), ControlGen: generation, GuestToolsBridgeActive: bridgeActive,
		TraceEnabled: r.Enabled(), RecentSummary: r.pluginSummary(root, pluginID),
	}
}
