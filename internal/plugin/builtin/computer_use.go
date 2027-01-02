package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// ComputerUseService is the host-owned console surface exposed to in-process
// features and permission-checked Sidecar Host API handlers.
type ComputerUseService interface {
	WithVM(ctx context.Context, vmDir string, operation func(context.Context) error) error
	Screendump(ctx context.Context, vmDir, path string) (string, error)
	ScreendumpDisplay(ctx context.Context, vmDir, path, device string, head int) (string, error)
	TypeText(ctx context.Context, vmDir, text string, progress func(done, total int)) (int, error)
	Forget(ctx context.Context, vmDir string) error
	Close()
	SendPasteShortcut(ctx context.Context, vmDir string) error
	SendPasteShortcutCombo(ctx context.Context, vmDir, combo string) error
	SendAbsoluteClickAndPaste(ctx context.Context, vmDir string, normX, normY float64, activateClick bool, commandKey string, focusWait time.Duration) error
	PointerAvailable(ctx context.Context, vmDir string) (bool, error)
	MouseMove(ctx context.Context, vmDir string, x, y, width, height int) error
	MouseButton(ctx context.Context, vmDir, button string, down bool) error
	MouseButtonAt(ctx context.Context, vmDir string, x, y, width, height int, button string, down bool) error
	MouseClick(ctx context.Context, vmDir, button string) error
	MouseScroll(ctx context.Context, vmDir string, delta int, horizontal bool) error
	PressKey(ctx context.Context, vmDir, key string, modifiers ...string) error
	SendKey(ctx context.Context, vmDir, key string, down bool) error
	ReleaseInputs(ctx context.Context, vmDir string, keys, buttons []string) error
}

// VMRebootMode describes how host reboot recovery is orchestrated for a VM.
type VMRebootMode string

const (
	// VMRebootModeNone means no host-side reboot watcher is needed.
	VMRebootModeNone VMRebootMode = "none"
	// VMRebootModeQMP uses legacy QEMU QMP RESET event watching.
	VMRebootModeQMP VMRebootMode = "qmp"
	// VMRebootModeSupervisor uses FyRun's process supervisor (exit code 10 relaunch).
	VMRebootModeSupervisor VMRebootMode = "supervisor"
)

// VMRebootNotification describes a VM reboot event (such as a FyRun supervisor
// relaunch) used to invalidate stale console sessions and notify observers.
type VMRebootNotification struct {
	VMName      string       `json:"vm_name"`
	VMDir       string       `json:"vm_dir"`
	DriverID    string       `json:"driver_id,omitempty"`
	RuntimeKind string       `json:"runtime_kind,omitempty"`
	Mode        VMRebootMode `json:"mode"`
	Attempt     int          `json:"attempt,omitempty"`
	PID         int          `json:"pid,omitempty"`
	Endpoint    string       `json:"endpoint,omitempty"`
}

// VMRebootWatchRequest carries the start outcome used to decide whether a
// legacy QMP cold-reboot watcher should be started or bypassed for FyRun.
type VMRebootWatchRequest struct {
	VMName      string
	VMDir       string
	RuntimeKind string
	PostStart   []plugin.PostStartAction
}

// ComputerUseRuntime adapts Computer Use endpoint resolution, console session
// invalidation, and reboot coordination across QEMU (QMP) and FyRun (control
// RPC + supervisor reboot model).
type ComputerUseRuntime struct {
	Service   ComputerUseService
	Callbacks HostCallbacks
	resolver  *cachedQMPResolver
}

const (
	qmpProbeBackoff     = 15 * time.Second
	fyRunStateFileName  = "fyrun.state.json"
	fyRunEndpointScheme = "fyrun://"
	fyRunPipePrefix     = `\\.\pipe\reims-fyrun-`
)

type fyRunStateRecord struct {
	PID       int    `json:"pid"`
	CreatedAt int64  `json:"created_at"`
	Endpoint  string `json:"endpoint"`
}

type qmpCacheEntry struct {
	path       string
	retryAfter time.Time
}

type cachedQMPResolver struct {
	mu            sync.Mutex
	entries       map[string]qmpCacheEntry
	now           func() time.Time
	lstat         func(string) (os.FileInfo, error)
	fallback      func(dir string) string
	probe         func(ctx context.Context, dir string) (resolved string, ok bool)
	customResolve func(ctx context.Context, dir string) (endpoint string, ok bool)
}

func newCachedQMPResolver(
	fallback func(dir string) string,
	probe func(ctx context.Context, dir string) (string, bool),
) *cachedQMPResolver {
	return &cachedQMPResolver{
		entries:  make(map[string]qmpCacheEntry),
		now:      time.Now,
		lstat:    os.Lstat,
		fallback: fallback,
		probe:    probe,
	}
}

func (r *cachedQMPResolver) key(dir string) string {
	return strings.ToLower(filepath.Clean(dir))
}

func (r *cachedQMPResolver) Invalidate(dir string) {
	if r == nil || dir == "" {
		return
	}
	r.mu.Lock()
	delete(r.entries, r.key(dir))
	r.mu.Unlock()
}

func (r *cachedQMPResolver) Resolve(ctx context.Context, dir string) string {
	if r == nil {
		return ""
	}
	if r.customResolve != nil {
		if ep, ok := r.customResolve(ctx, dir); ok && strings.TrimSpace(ep) != "" {
			return strings.TrimSpace(ep)
		}
	}
	// FyRun VMs advertise their live control endpoint in fyrun.state.json;
	// resolve it directly without spawning legacy QEMU/QMP probes.
	if ep, ok := readFyRunControlEndpoint(dir); ok {
		return ep
	}

	k := r.key(dir)
	now := r.now()
	r.mu.Lock()
	entry, has := r.entries[k]
	r.mu.Unlock()
	if has {
		if entry.path != "" {
			if isFyRunEndpoint(entry.path) {
				return entry.path
			}
			if _, err := r.lstat(entry.path); err == nil {
				return entry.path
			}
		} else if now.Before(entry.retryAfter) {
			return r.fallback(dir)
		}
	}
	resolved, ok := r.probe(ctx, dir)
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok && resolved != "" {
		if isFyRunEndpoint(resolved) {
			r.entries[k] = qmpCacheEntry{path: resolved}
			return resolved
		}
		if _, err := r.lstat(resolved); err == nil {
			r.entries[k] = qmpCacheEntry{path: resolved}
			return resolved
		}
		delete(r.entries, k)
		return resolved
	}
	r.entries[k] = qmpCacheEntry{retryAfter: r.now().Add(qmpProbeBackoff)}
	if resolved != "" {
		return resolved
	}
	return r.fallback(dir)
}

func isFyRunEndpoint(endpoint string) bool {
	lower := strings.ToLower(strings.TrimSpace(endpoint))
	return strings.HasPrefix(lower, fyRunEndpointScheme) || strings.HasPrefix(lower, fyRunPipePrefix)
}

func normalizeFyRunControlEndpoint(endpoint string) string {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return ""
	}
	if isFyRunEndpoint(ep) {
		return ep
	}
	// Prefix non-Windows Unix socket paths with fyrun:// so console.Manager's
	// WithFyRun transport router unambiguously distinguishes them from QMP.
	return fyRunEndpointScheme + ep
}

func readFyRunControlEndpoint(vmDir string) (string, bool) {
	if strings.TrimSpace(vmDir) == "" {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, fyRunStateFileName))
	if err != nil {
		return "", false
	}
	var st fyRunStateRecord
	if json.Unmarshal(raw, &st) != nil {
		return "", false
	}
	ep := normalizeFyRunControlEndpoint(st.Endpoint)
	if ep == "" {
		return "", false
	}
	return ep, true
}

func hasFyRunStateFile(vmDir string) bool {
	_, ok := readFyRunControlEndpoint(vmDir)
	return ok
}

func newConsoleEndpointResolver(
	getConfig func() config.Config,
	customResolve func(context.Context, string) (string, bool),
) *cachedQMPResolver {
	fallback := func(dir string) string {
		loc := qmp.SocketLocation{Directory: dir}
		if getConfig != nil {
			cfg := getConfig()
			if cfg.DataRoot != "" {
				loc.TempDir = cfg.TempDir()
			}
		}
		return loc.Resolve()
	}
	probe := func(ctx context.Context, dir string) (string, bool) {
		if getConfig == nil || runtime.GOOS != "windows" {
			return fallback(dir), false
		}
		cfg := getConfig()
		location := qmp.SocketLocation{Directory: dir}
		if cfg.DataRoot == "" {
			return location.Resolve(), false
		}
		location.TempDir = cfg.TempDir()
		vms, err := reims.ListRegisteredVMs(cfg.DataRoot)
		if err != nil {
			return location.Resolve(), false
		}
		i := slices.IndexFunc(vms, func(vm driver.VMInfo) bool {
			return strings.EqualFold(filepath.Clean(dir), vm.Directory)
		})
		if i < 0 {
			return location.Resolve(), false
		}
		location.Name = vms[i].Name
		active, err := rt.ResolveActive(&cfg)
		if err != nil {
			return location.Resolve(), false
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		d, err := reims.NewClient(&cfg, *active).InspectVM(probeCtx, location.Name)
		if err != nil {
			return location.Resolve(), false
		}
		if strings.EqualFold(filepath.Clean(d.Directory), vms[i].Directory) {
			location.Reported = d.QMPSocket
		}
		return location.Resolve(), true
	}
	resolver := newCachedQMPResolver(fallback, probe)
	resolver.customResolve = customResolve
	return resolver
}

func newConsoleManagerForResolver(resolver *cachedQMPResolver) *console.Manager {
	if resolver == nil {
		return console.NewManager()
	}
	return console.NewManagerWithResolver(resolver.Resolve)
}

// NewComputerUseManager also serves the desktop fallback when the plugin is disabled.
func NewComputerUseManager(getConfig func() config.Config) *console.Manager {
	return newConsoleManagerForResolver(newConsoleEndpointResolver(getConfig, nil))
}

// ResolveEndpoint returns the active console endpoint for vmDir, preferring
// injected resolvers and FyRun state files before legacy QMP probing.
func (r *ComputerUseRuntime) ResolveEndpoint(ctx context.Context, vmDir string) string {
	if r == nil {
		return ""
	}
	if r.resolver == nil {
		r.resolver = newConsoleEndpointResolver(r.Callbacks.GetConfig, r.Callbacks.ResolveConsoleEndpoint)
	}
	return r.resolver.Resolve(ctx, vmDir)
}

// ConfigureRebootWatch decides whether a started VM should attach a legacy
// QMP cold-reboot watcher or rely on FyRun's supervisor reboot loop. FyRun VMs
// never start a qmp.watch_cold_reboot watcher.
func (r *ComputerUseRuntime) ConfigureRebootWatch(req VMRebootWatchRequest) VMRebootMode {
	if r == nil {
		return VMRebootModeNone
	}
	if req.RuntimeKind == rt.FyRunKind || hasFyRunStateFile(req.VMDir) {
		return VMRebootModeSupervisor
	}
	for _, action := range req.PostStart {
		if action.Kind != "qmp.watch_cold_reboot" {
			continue
		}
		addr, _ := action.Params["qmp_addr"].(string)
		if strings.TrimSpace(addr) == "" {
			continue
		}
		if r.Callbacks.StartColdReboot != nil && strings.TrimSpace(req.VMName) != "" {
			r.Callbacks.StartColdReboot(req.VMName, addr)
		}
		return VMRebootModeQMP
	}
	return VMRebootModeNone
}

// HandleSupervisorReboot invalidates cached endpoints, evicts stale console
// sessions so Computer Use / reims.agent reconnects cleanly to the relaunched
// FyRun process, and notifies registered reboot observers.
func (r *ComputerUseRuntime) HandleSupervisorReboot(ctx context.Context, ev VMRebootNotification) error {
	if r == nil {
		return nil
	}
	if ev.Mode == "" {
		ev.Mode = VMRebootModeSupervisor
	}
	if ev.RuntimeKind == "" {
		ev.RuntimeKind = rt.FyRunKind
	}
	if ev.Endpoint == "" && ev.VMDir != "" {
		if ep, ok := readFyRunControlEndpoint(ev.VMDir); ok {
			ev.Endpoint = ep
		}
	}
	if r.resolver != nil && ev.VMDir != "" {
		r.resolver.Invalidate(ev.VMDir)
	}
	var forgetErr error
	if r.Service != nil && ev.VMDir != "" {
		forgetErr = r.Service.Forget(ctx, ev.VMDir)
	}
	if r.Callbacks.Log != nil && ev.VMName != "" {
		r.Callbacks.Log("computer-use", fmt.Sprintf("VM %s rebooted via %s (attempt %d, pid %d); console session reset", ev.VMName, ev.Mode, ev.Attempt, ev.PID))
	}
	if r.Callbacks.OnVMReboot != nil {
		r.Callbacks.OnVMReboot(ev)
	}
	return forgetErr
}

func isSupervisorRebootPayload(ev plugin.VMEventPayload) bool {
	if len(ev.Extra) == 0 {
		return false
	}
	if reboot, ok := ev.Extra["reboot"].(bool); ok && reboot {
		return true
	}
	if attempt := extraInt(ev.Extra["attempt"]); attempt > 1 {
		return true
	}
	return false
}

func extraInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func rebootNotificationFromPayload(ev plugin.VMEventPayload) VMRebootNotification {
	runtimeKind, _ := ev.Extra["runtime_kind"].(string)
	endpoint, _ := ev.Extra["endpoint"].(string)
	pid := ev.PID
	if pid == 0 {
		pid = extraInt(ev.Extra["pid"])
	}
	mode := VMRebootModeSupervisor
	if runtimeKind != "" && runtimeKind != rt.FyRunKind && !isFyRunEndpoint(endpoint) && !hasFyRunStateFile(ev.VMDir) {
		mode = VMRebootModeQMP
	}
	return VMRebootNotification{
		VMName:      ev.VMName,
		VMDir:       ev.VMDir,
		DriverID:    ev.DriverID,
		RuntimeKind: runtimeKind,
		Mode:        mode,
		Attempt:     extraInt(ev.Extra["attempt"]),
		PID:         pid,
		Endpoint:    normalizeFyRunControlEndpoint(endpoint),
	}
}

func defComputerUse(ver string, cb HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      IDComputerUse,
			Version: ver,
			Name:    plugin.LocalizedText{ZhCN: "虚拟机交互", EnUS: "Computer Use"},
			Description: plugin.LocalizedText{
				ZhCN: "通过宿主控制台串行访问虚拟机屏幕、鼠标和键盘",
				EnUS: "Serializes host console access to VM screens, pointers, and keyboards",
			},
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Icon:           iconComputerUse,
			Provides:       []plugin.ServiceProvision{{Service: ServiceComputerUse, Version: "1.0.0"}},
			Permissions:    []string{"vm:screen", "qmp:write"},
			DefaultEnabled: true,
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: desiredFn(IDComputerUse, true),
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			resolver := newConsoleEndpointResolver(cb.GetConfig, cb.ResolveConsoleEndpoint)
			var service ComputerUseService
			if cb.NewComputerUseService != nil {
				service = cb.NewComputerUseService(resolver.Resolve)
			}
			if service == nil {
				service = newConsoleManagerForResolver(resolver)
			}
			cuRuntime := &ComputerUseRuntime{
				Service:   service,
				Callbacks: cb,
				resolver:  resolver,
			}
			sc.Provide(ServiceComputerUse, "1.0.0", service)
			sc.OnDispose(service.Close)
			for _, event := range []string{plugin.EventVMBeforeStop, plugin.EventVMDeleted} {
				sc.Registry().Hooks().Subscribe(sc, plugin.HookRegistration{
					Event:   event,
					Builtin: true,
					Handler: func(ctx context.Context, raw any) (any, error) {
						payload, ok := raw.(plugin.VMEventPayload)
						if !ok || payload.VMDir == "" {
							return nil, nil
						}
						resolver.Invalidate(payload.VMDir)
						return nil, service.Forget(ctx, payload.VMDir)
					},
				})
			}
			sc.Registry().Hooks().Subscribe(sc, plugin.HookRegistration{
				Event:   plugin.EventVMAfterStart,
				Builtin: true,
				Handler: func(ctx context.Context, raw any) (any, error) {
					payload, ok := raw.(plugin.VMEventPayload)
					if !ok {
						return nil, nil
					}
					if isSupervisorRebootPayload(payload) {
						return nil, cuRuntime.HandleSupervisorReboot(ctx, rebootNotificationFromPayload(payload))
					}
					if payload.VMDir == "" {
						return nil, nil
					}
					resolver.Invalidate(payload.VMDir)
					return nil, service.Forget(ctx, payload.VMDir)
				},
			})
			return nil
		},
	}
}
