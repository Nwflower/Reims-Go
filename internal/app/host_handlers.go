package app

import "github.com/Nwflower/reims-go/internal/plugin"

// Handlers returns every host-owned RPC a Sidecar may call, each guarded
// by its own permission check.
func (h *HostAPIService) Handlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	out := map[string]plugin.RPCRequestHandler{}
	for _, set := range []map[string]plugin.RPCRequestHandler{
		h.app.computerUseHostHandlers(mgr, pluginID),
		h.app.confirmHostHandlers(mgr, pluginID),
		h.app.sessionHostHandlers(mgr, pluginID),
		h.app.secretHostHandlers(mgr, pluginID),
		h.app.downloadHostHandlers(mgr, pluginID),
		h.elevateHostHandlers(mgr, pluginID),
	} {
		for method, handler := range set {
			out[method] = handler
		}
	}
	return out
}
