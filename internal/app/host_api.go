package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// hostMethodHandler serves one host/* request. The caller has already been
// authorized for the method.
type hostMethodHandler func(ctx context.Context, raw json.RawMessage) (any, error)

// hostMethodHost is what serving a host/* method needs from the plugin kernel.
// *plugin.Manager satisfies it; a test can supply a broker and a registry.
type hostMethodHost interface {
	Broker() *plugin.Broker
	Registry() *plugin.Registry
}

// authorizeHostMethod checks every permission the contract catalog lists for
// method. A method whose authorization depends on the request URL carries
// pluginproto.OriginPermission and is authorized by its own handler, which is
// the only place that sees the URL.
func authorizeHostMethod(host hostMethodHost, pluginID, method string) error {
	spec, ok := pluginproto.Lookup(method)
	if !ok {
		return &plugin.RPCError{Code: plugin.RPCMethodNotFound, Message: "method not found: " + method}
	}
	if host == nil || host.Broker() == nil {
		return errors.New("plugin manager is unavailable")
	}
	return host.Broker().AuthorizeAll(pluginID, method, spec.Permissions)
}

// strictHostParams reports whether requests of pluginID to method are decoded
// strictly. Only a plugin that declares pluginApi 1.3 or newer opts in, so a
// released plugin sending a field this host has not implemented keeps working
// until it is updated, while a new plugin learns about a typo at once.
func strictHostParams(host hostMethodHost, pluginID, method string) bool {
	spec, ok := pluginproto.Lookup(method)
	if !ok || !spec.StrictParams || host == nil || host.Registry() == nil {
		return false
	}
	manifest, found := host.Registry().ManifestOf(pluginID)
	if !found || manifest.Engines.PluginAPI == "" {
		return false
	}
	return plugin.RangeRequiresAtLeast(manifest.Engines.PluginAPI, pluginproto.StrictParamsVersion)
}

func decodeHostInto(host hostMethodHost, pluginID, method string, raw json.RawMessage, out any) error {
	if err := pluginproto.DecodeInto(method, raw, strictHostParams(host, pluginID, method), out); err != nil {
		var invalid *pluginproto.InvalidParamsError
		if errors.As(err, &invalid) {
			return &plugin.RPCError{Code: plugin.RPCInvalidParams, Message: invalid.Error()}
		}
		return err
	}
	return nil
}

// decodeHostParams decodes one host request through the shared contract types
// and answers a request the contract rejects with JSON-RPC -32602.
func decodeHostParams[T any](host hostMethodHost, pluginID, method string, raw json.RawMessage) (T, error) {
	var out T
	err := decodeHostInto(host, pluginID, method, raw, &out)
	return out, err
}

// hostMethod wraps one host/* method: it authorizes from the contract catalog,
// audits the call under the method name, and hands the request to run. No
// handler states its own permission, so a permission cannot drift from the
// method it guards.
func (h *HostAPIService) hostMethod(host hostMethodHost, pluginID, method string, run hostMethodHandler) plugin.RPCRequestHandler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := authorizeHostMethod(host, pluginID, method); err != nil {
			return nil, err
		}
		result, err := run(ctx, raw)
		broker := host.Broker()
		if err != nil {
			broker.Audit(pluginID, "HOST_API_ERROR", method)
			return nil, err
		}
		broker.Audit(pluginID, "HOST_API", method)
		return result, nil
	}
}

type callerScope struct{}
type callerGuard struct{}

func requestGuard(ctx context.Context, a *App, mgr *plugin.Manager) *controlResumeGuard {
	if g, _ := ctx.Value(callerGuard{}).(*controlResumeGuard); g != nil {
		return g
	}
	return a.capturePluginGenGuard(mgr)
}

// hostVMMethod wraps a handler that needs the manager and the calling plugin.
// When permission authorization fails (outside transient rate limits), active
// remote-control sessions for that plugin are aborted immediately.
func (h vmHost) hostVMMethod(method string, run computerUseVMHandler) plugin.RPCRequestHandler {
	mgr, pluginID := h.mgr, h.pluginID
	return func(ctx context.Context, raw json.RawMessage) (result any, err error) {
		if method == "host/console.batch" {
			var cancel context.CancelFunc
			ctx, cancel = console.BatchContext(ctx)
			defer cancel()
		}
		ctx, request := vmuse.BeginHost(ctx, method)
		completed := false
		defer request.EndOnReturn(&completed, &err)
		vmuse.TraceFromContext(ctx).BindCaller(h.root, pluginID)
		auth := vmuse.StartSpan(ctx, vmuse.HostAuth)
		var guard *controlResumeGuard
		if h.app != nil {
			guard = h.app.capturePluginGenGuard(mgr)
		}
		if h.root != nil && guard != nil && !h.root.Matches(guard.dataRootGen) {
			auth.End()
			completed = true
			return nil, context.Canceled
		}
		if method == "host/console.batch" {
			// The batch handler charges exactly one token per validated step.
			_, err = mgr.Broker().CheckActive(pluginID)
		} else if method != "host/session.end" || !h.canEndSession(ctx, raw) {
			err = authorizeHostMethod(mgr, pluginID, method)
		}
		auth.End()
		if err != nil {
			if h.app != nil && !strings.Contains(strings.ToLower(err.Error()), "rate limit") {
				h.app.abortAgentSessionsForPluginPermissionDenial(ctx, mgr, pluginID, parseVMRefFromRaw(raw), "permission_denied", method == "host/session.begin", guard)
			}
			completed = true
			return nil, err
		}
		ctx = context.WithValue(ctx, callerScope{}, h.root)
		ctx = context.WithValue(ctx, callerGuard{}, guard)
		result, err = run(ctx, raw, mgr, pluginID)
		audit := vmuse.StartSpan(ctx, vmuse.HostBrokerAudit)
		action, detail, err := vmuse.HostAudit(ctx, method, result, err)
		if err != nil {
			result = nil
		}
		mgr.Broker().Audit(pluginID, action, detail)
		audit.End()
		completed = true
		return result, err
	}
}
