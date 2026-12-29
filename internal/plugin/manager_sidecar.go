package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// NotifySidecar sends a fire-and-forget notification (such as
// `download/progress`) to pluginID's running Sidecar or active in-process
// endpoint. It never wakes an idle Sidecar and is a no-op when there is none.
func (m *Manager) NotifySidecar(pluginID, method string, params any) {
	if m == nil {
		return
	}
	m.mu.RLock()
	supervisor := m.supervisors[pluginID]
	m.mu.RUnlock()
	if supervisor != nil {
		supervisor.NotifyIfRunning(method, params)
		return
	}
	if m.registry != nil {
		if ep := m.registry.InProcessEndpoint(pluginID); ep != nil {
			ep.Notify(method, params)
		}
	}
}

// NotifyRunningSidecars broadcasts a notification to every currently running
// Sidecar and active in-process endpoint without waking idle Sidecars.
func (m *Manager) NotifyRunningSidecars(method string, params any) {
	if m == nil {
		return
	}
	m.mu.RLock()
	sups := make([]*SidecarSupervisor, 0, len(m.supervisors))
	for _, sup := range m.supervisors {
		if sup != nil {
			sups = append(sups, sup)
		}
	}
	m.mu.RUnlock()
	for _, sup := range sups {
		sup.NotifyIfRunning(method, params)
	}
	if m.registry != nil {
		for _, ep := range m.registry.InProcessEndpoints() {
			ep.Notify(method, params)
		}
	}
}

// CallSidecar invokes a JSON-RPC method on pluginID's Sidecar supervisor
// (starting it lazily if needed) or active in-process endpoint.
func (m *Manager) CallSidecar(ctx context.Context, pluginID, method string, params any, out any) error {
	if m == nil {
		return errors.New("plugin manager is unavailable")
	}
	m.mu.RLock()
	supervisor := m.supervisors[pluginID]
	m.mu.RUnlock()
	if supervisor != nil {
		return supervisor.Call(ctx, method, params, out)
	}
	if m.registry != nil {
		if ep := m.registry.InProcessEndpoint(pluginID); ep != nil {
			return ep.Call(ctx, method, params, out)
		}
	}
	return fmt.Errorf("plugin %q has no active sidecar or in-process endpoint", pluginID)
}

// CallHostAPI invokes a host-owned reverse RPC handler on behalf of an active
// in-process plugin. Built-in methods ("host/notify", "host/audit") go through
// the broker directly, and all other methods dispatch to the same HostHandlers
// map registered as Sidecar ExtraHandlers (where the host embedder wraps every
// handler with catalog permission authorization, strict param decoding, and
// audit logging).
func (m *Manager) CallHostAPI(ctx context.Context, pluginID, method string, params any, out any) error {
	if m == nil || m.registry == nil {
		return errors.New("plugin manager is unavailable")
	}
	if !m.registry.IsActive(pluginID) {
		return fmt.Errorf("plugin %q is not active", pluginID)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var rawParams json.RawMessage
	switch v := params.(type) {
	case nil:
		rawParams = json.RawMessage("{}")
	case json.RawMessage:
		if len(v) == 0 {
			rawParams = json.RawMessage("{}")
		} else {
			rawParams = v
		}
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("marshal host API params for %s: %w", method, err)
		}
		rawParams = b
	}

	handler := brokerHostHandlers(pluginID, m.broker)[method]
	if handler != nil {
		spec, ok := pluginproto.Lookup(method)
		if !ok || m.broker == nil {
			return fmt.Errorf("host API method %q is unavailable", method)
		}
		if err := m.broker.AuthorizeAll(pluginID, method, spec.Permissions); err != nil {
			return err
		}
	} else if m.opts.HostHandlers != nil {
		handler = m.opts.HostHandlers(pluginID)[method]
	}
	if handler == nil {
		return fmt.Errorf("host API method %q is unavailable", method)
	}
	res, err := handler(ctx, rawParams)
	if err != nil {
		return err
	}
	if out != nil {
		b, err := json.Marshal(res)
		if err != nil {
			return fmt.Errorf("marshal host API response for %s: %w", method, err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("decode host API response for %s: %w", method, err)
		}
	}
	return nil
}

// ChannelSessionClosed tells pluginID's running Sidecar that one client
// connection to channelID has ended, so it can cancel that connection's calls
// and release anything it still holds. It never wakes an idle Sidecar.
func (m *Manager) ChannelSessionClosed(pluginID, channelID, session string) {
	if m == nil || session == "" || strings.TrimSpace(channelID) == "" {
		return
	}
	m.NotifySidecar(pluginID, "channel/"+channelID+"/closed", map[string]string{"session": session})
}

// ChannelMessage forwards one JSON line to a declared, active Sidecar channel.
// session identifies the client connection, so a Sidecar can scope request ids
// and cancellation per connection. Channel payloads are never written to the
// host audit log.
func (m *Manager) ChannelMessage(ctx context.Context, pluginID, channelID, session string, message json.RawMessage) (json.RawMessage, error) {
	if m == nil || m.registry == nil {
		return nil, errors.New("plugin manager is unavailable")
	}
	if len(message) == 0 || len(message) > maxRPCFrameBytes || !json.Valid(message) {
		return nil, errors.New("channel message must be valid JSON within the frame limit")
	}
	manifest, ok := m.registry.ManifestOf(pluginID)
	if !ok {
		return nil, fmt.Errorf("plugin %q is not installed", pluginID)
	}
	declared := false
	for _, channel := range manifest.Contributes.Channels {
		if channel.ID == channelID && channel.Framing == "jsonl" {
			declared = true
			break
		}
	}
	if !declared {
		return nil, fmt.Errorf("plugin %q does not declare JSONL channel %q", pluginID, channelID)
	}
	if !m.registry.IsActive(pluginID) {
		return nil, fmt.Errorf("plugin %q is not enabled", pluginID)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.RLock()
	supervisor := m.supervisors[pluginID]
	m.mu.RUnlock()
	if supervisor == nil {
		return nil, fmt.Errorf("plugin %q channel is unavailable", pluginID)
	}
	var response struct {
		Message json.RawMessage `json:"message"`
	}
	params := map[string]any{"message": message}
	if session != "" {
		params["session"] = session
	}
	err := supervisor.Call(ctx, "channel/"+channelID+"/message", params, &response)
	if err != nil {
		return nil, err
	}
	if len(response.Message) > maxRPCFrameBytes || (len(response.Message) > 0 && string(response.Message) != "null" && !json.Valid(response.Message)) {
		return nil, errors.New("Sidecar returned an invalid channel message")
	}
	m.broker.Audit(pluginID, "CHANNEL_MESSAGE", channelID)
	return response.Message, nil
}

func (o SidecarOptions) setWorkingDirectory(cmd *exec.Cmd) error {
	cmd.Dir = o.QueryWorkDir
	if cmd.Dir != "" || o.DataDir == "" {
		return nil
	}
	cmd.Dir = o.DataDir
	return os.MkdirAll(o.DataDir, 0o755)
}

func (m *Manager) buildSidecarActivator(man Manifest, exePath string) Activator {
	return func(ctx context.Context, sc *Scope) error {
		pid := man.ID
		var (
			extraHandlers map[string]RPCRequestHandler
			dlHub         *downloaderProgressHub
		)
		if len(man.Contributes.Downloaders) > 0 {
			dlHub = newDownloaderProgressHub()
		}
		if m.opts.HostHandlers != nil {
			if extraHandlers == nil {
				extraHandlers = make(map[string]RPCRequestHandler)
			}
			for method, handler := range m.opts.HostHandlers(pid) {
				if _, exists := extraHandlers[method]; exists {
					return fmt.Errorf("Sidecar Host API method %q is already registered", method)
				}
				extraHandlers[method] = handler
			}
		}
		appDataRoot := ""
		if strings.TrimSpace(m.layout.Root) != "" {
			appDataRoot = filepath.Dir(filepath.Clean(m.layout.Root))
		}
		dataDir := m.layout.DataDir(pid)
		var queryDir string
		if m.opts.ReadOnly {
			dir, err := os.MkdirTemp("", "reims-plugin-query-*")
			if err != nil {
				return err
			}
			sc.OnDispose(func() { _ = os.RemoveAll(dir) })
			queryDir = dir
			// Keep existing plugin settings readable, but never create a
			// missing data directory in the VM library for a query.
			if _, err := os.Stat(dataDir); errors.Is(err, os.ErrNotExist) {
				dataDir = dir
			} else if err != nil {
				return err
			}
		}
		sup := NewSidecarSupervisor(SidecarOptions{
			PluginID:      pid,
			ExePath:       exePath,
			Sandbox:       man.Sandbox,
			DataDir:       dataDir,
			QueryWorkDir:  queryDir,
			AppDataRoot:   appDataRoot,
			Broker:        m.broker,
			Registry:      m.registry,
			IdleTimeout:   5 * time.Minute,
			ExtraHandlers: extraHandlers,
			DownloaderHub: dlHub,
			OnExit: func() {
				if m.opts.OnSidecarStopped != nil {
					m.opts.OnSidecarStopped(pid)
				}
			},
			LocaleProvider: func() (string, []string, map[string]string) {
				loc := m.CurrentLocale()
				chain := i18n.FallbackChain(loc)
				strChain := make([]string, len(chain))
				for i, c := range chain {
					strChain[i] = string(c)
				}
				return string(loc), strChain, m.PluginL10nBundle(pid, loc)
			},
		})
		m.mu.Lock()
		m.supervisors[pid] = sup
		m.mu.Unlock()

		sc.OnDispose(func() {
			sup.Stop()
			m.mu.Lock()
			if m.supervisors[pid] == sup {
				delete(m.supervisors, pid)
			}
			m.mu.Unlock()
			if m.opts.OnSidecarStopped != nil {
				m.opts.OnSidecarStopped(pid)
			}
		})

		// Wire Sidecar hooks.
		for _, hk := range man.Contributes.Hooks {
			h := hk
			m.registry.Hooks().Subscribe(sc, HookRegistration{
				PluginID:        pid,
				Event:           h.Event,
				Priority:        h.Priority,
				Blocking:        h.Blocking,
				BlockingAllowed: h.Event == EventVMBeforeStart && slices.Contains(man.Permissions, "vm:intent"),
				OnFailure:       h.OnFailure,
				Handler: func(hctx context.Context, payload any) (any, error) {
					switch h.Event {
					case EventVMBeforeStart:
						var intent StartIntent
						if err := sup.Call(hctx, "hook/"+h.Event, payload, &intent); err != nil {
							return nil, err
						}
						intent.PluginID = pid
						return intent, nil
					case EventHostPreflight:
						var pr PreflightResult
						if err := sup.Call(hctx, "hook/"+h.Event, payload, &pr); err != nil {
							return nil, err
						}
						return pr, nil
					case EventVMBeforeCreate:
						var bcr BeforeCreateResult
						if err := sup.Call(hctx, "hook/"+h.Event, payload, &bcr); err != nil {
							return nil, err
						}
						return bcr, nil
					default:
						var out any
						err := sup.Call(hctx, "hook/"+h.Event, payload, &out)
						return out, err
					}
				},
			})
		}

		// Wire Sidecar commands.
		for _, cmd := range man.Contributes.Commands {
			c := cmd
			m.registry.RegisterCommand(sc, c, func(cctx context.Context, args map[string]any) (any, error) {
				var out any
				err := sup.Call(cctx, "command/invoke", map[string]any{
					"command": c.ID,
					"args":    args,
				}, &out)
				return out, err
			})
		}

		// Wire Sidecar diagnostics collectors.
		for _, diag := range man.Contributes.Diagnostics {
			dg := diag
			m.registry.RegisterDiagnostics(sc, dg, func(dctx context.Context, vmName string) (DiagnosticsEntry, error) {
				var entry DiagnosticsEntry
				err := sup.Call(dctx, "diagnostics/collect", map[string]any{
					"id":      dg.ID,
					"vm_name": vmName,
				}, &entry)
				return entry, err
			})
		}

		// Wire Sidecar guest drivers.
		if m.opts.SidecarDriverFactory != nil {
			for _, gd := range man.Contributes.GuestDrivers {
				drv := m.opts.SidecarDriverFactory(gd, sup)
				if drv != nil {
					m.registry.RegisterGuestDriver(sc, gd.ID, drv)
				}
			}
		}

		// Wire Sidecar downloaders.
		if dlHub != nil {
			for _, dl := range man.Contributes.Downloaders {
				d := dl
				if d.Priority == 0 {
					d.Priority = 100 // external L3 downloaders override builtin (50) by default
				}
				m.registry.RegisterDownloader(sc, d, newSidecarDownloader(d, sup, dlHub, func() (map[string]any, error) {
					return m.DownloaderSettings(pid)
				}))
			}
		}

		// Eagerly start only if activation explicitly includes "onStartup" (§8).
		for _, act := range man.Activation {
			if !m.opts.ReadOnly && strings.EqualFold(act, "onStartup") {
				if err := sup.EnsureStarted(ctx); err != nil {
					return err
				}
				break
			}
		}
		return nil
	}
}
