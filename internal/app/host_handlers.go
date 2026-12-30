package app

import (
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

// Capture the root when constructing the plugin manager. An outgoing manager
// may still ask for fresh in-process handlers after a directory switch.
type vmHost struct {
	*HostAPIService
	root     *vmuse.Root
	mgr      *plugin.Manager
	pluginID string
}

func (h *HostAPIService) traceRootLocked(gen uint64) *vmuse.Root {
	if !h.traceRoot.Matches(gen) {
		h.traceRoot = vmuse.Default.AdvanceRoot(gen)
	}
	return h.traceRoot
}

// Handlers returns every host-owned RPC a Sidecar may call, each guarded
// by its own permission check.
func (h *HostAPIService) Handlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	h.app.mu.Lock()
	root := h.traceRootLocked(h.app.shell.dataRootGen)
	h.app.mu.Unlock()
	return h.handlers(mgr, pluginID, root)
}

func (h *HostAPIService) handlers(mgr *plugin.Manager, pluginID string, root *vmuse.Root) map[string]plugin.RPCRequestHandler {
	vm := vmHost{h, root, mgr, pluginID}
	out := map[string]plugin.RPCRequestHandler{}
	for _, set := range []map[string]plugin.RPCRequestHandler{
		vm.computerUseHostHandlers(),
		h.app.confirmHostHandlers(mgr, pluginID),
		vm.sessionHostHandlers(),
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
