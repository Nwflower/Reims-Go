// Package driver defines VM identity, inventory and display contracts without
// the registry. Keep the package name for the existing Wails driver.* models.
package driver

import (
	"context"
	"errors"
	"strings"
)

const (
	BuiltinReimsMacOSDriverID = "builtin.driver.reims-macos"
	CapHosted                 = "hosted"
	CapWindow                 = "window"
	CapNativeDisplay          = "native_display"
)

// HasCapability reports whether caps contains capability.
func HasCapability(caps []string, capability string) bool {
	for _, c := range caps {
		if c == capability {
			return true
		}
	}
	return false
}

// IsHosted reports whether caps marks a driver-hosted VM.
func IsHosted(caps []string) bool { return HasCapability(caps, CapHosted) }

// GuestOSInfo describes the guest operating system of a VM.
type GuestOSInfo struct {
	Family  string `json:"family,omitempty"`
	Distro  string `json:"distro,omitempty"`
	Version string `json:"version,omitempty"`
	Arch    string `json:"arch,omitempty"`
}

// VMListItem is the poll-facing process and state summary shared with the UI.
type VMListItem struct {
	Name         string       `json:"name"`
	DriverID     string       `json:"driver_id,omitempty"`
	Dir          string       `json:"dir"`
	PID          *int         `json:"pid"`
	State        string       `json:"state"`
	Headless     bool         `json:"headless,omitempty"`
	Capabilities []string     `json:"capabilities,omitempty"`
	GuestOS      *GuestOSInfo `json:"guest_os,omitempty"`
	Phase        string       `json:"phase,omitempty"`
	Ready        *bool        `json:"ready,omitempty"`
	Endpoints    []VMEndpoint `json:"endpoints,omitempty"`
}

// RunningPID is the VM's process ID, or 0 when it is not running or has no
// process on this host.
func (vm VMListItem) RunningPID() int {
	if vm.State != "running" || vm.PID == nil || *vm.PID <= 0 {
		return 0
	}
	return *vm.PID
}

// Sentinel errors for separated graceful shutdown and generation-checked force stop.
var (
	ErrGracefulShutdownTimeout   = errors.New("graceful shutdown timed out without forced termination")
	ErrSessionGenerationMismatch = errors.New("VM session generation mismatch")
	ErrVMNotRunning              = errors.New("VM is not running")
)

// NativeDisplayState describes a driver-managed native display window and its
// verified host process identity for hotkey, fullscreen, and first-frame gates.
type NativeDisplayState struct {
	SessionGen          uint64 `json:"session_gen,omitempty"`
	WindowGen           uint64 `json:"window_gen,omitempty"`
	DisplayPID          uint32 `json:"display_pid,omitempty"`
	ProcessCreateTime   int64  `json:"process_create_time,omitempty"`
	Active              bool   `json:"active,omitempty"`
	WindowCreated       bool   `json:"window_created,omitempty"`
	Fullscreen          bool   `json:"fullscreen,omitempty"`
	FullscreenPresented bool   `json:"fullscreen_presented,omitempty"`
	Width               int    `json:"width,omitempty"`
	Height              int    `json:"height,omitempty"`
	FrameCount          uint64 `json:"frame_count,omitempty"`
	HWND                uint64 `json:"hwnd,omitempty"`
}

// NativeDisplayDriver is an optional interface (gated by CapNativeDisplay, D3)
// for hosted drivers that own a native host display window.
type NativeDisplayDriver interface {
	DisplayState(ctx context.Context, name string) (NativeDisplayState, error)
	SetFullscreen(ctx context.Context, name string, fullscreen bool) (bool, error)
	FocusDisplay(ctx context.Context, name string) error
}

// WindowDriver lets a hosted driver bring its own guest viewer forward.
type WindowDriver interface {
	ShowWindow(context.Context, string) error
}

// RenamedDriverIDs maps a driver ID that VM owner markers may still carry
// to the ID that now provides that driver, for when a driver moves to
// another plugin (e.g. the built-in macOS driver becoming a market plugin,
// which cannot keep the reserved "builtin." prefix). Markers are not
// rewritten, so a downgrade still finds its own ID.
var RenamedDriverIDs = map[string]string{}

// CanonicalDriverID follows RenamedDriverIDs.
func CanonicalDriverID(id string) string {
	if to, ok := RenamedDriverIDs[id]; ok && to != "" {
		return to
	}
	return id
}

// VMEndpoint is one way to reach a running guest.
type VMEndpoint struct {
	Kind   string `json:"kind"`
	Host   string `json:"host,omitempty"`
	Port   int    `json:"port,omitempty"`
	User   string `json:"user,omitempty"`
	Distro string `json:"distro,omitempty"`
	VM     string `json:"vm,omitempty"`
	Serial string `json:"serial,omitempty"`
	Ready  bool   `json:"ready"`
}

// VMRef identifies a VM within its owning driver. Name alone is not globally
// unique: two drivers may expose VMs with the same name.
type VMRef struct {
	DriverID string `json:"driver_id"`
	Name     string `json:"name"`
}

func NewVMRef(driverID, name string) VMRef {
	driverID = CanonicalDriverID(strings.TrimSpace(driverID))
	if driverID == "" {
		driverID = BuiltinReimsMacOSDriverID
	}
	return VMRef{DriverID: driverID, Name: strings.TrimSpace(name)}
}

// Key is the stable settings/map key for a VM reference. Windows VM names
// cannot contain ':', so the driver/name boundary is unambiguous.
func (r VMRef) Key() string {
	r = NewVMRef(r.DriverID, r.Name)
	return r.DriverID + ":" + r.Name
}

func ParseVMRef(key string) (VMRef, bool) {
	driverID, name, ok := strings.Cut(strings.TrimSpace(key), ":")
	if !ok || strings.TrimSpace(driverID) == "" || strings.TrimSpace(name) == "" {
		return VMRef{}, false
	}
	return NewVMRef(driverID, name), true
}

// NormalizeVMKey canonicalizes either a qualified "<driver>:<name>" reference
// or a bare VM name into a canonical "<driver>:<name>" map key (defaulting bare
// names to BuiltinReimsMacOSDriverID). Returns "" for blank input.
func NormalizeVMKey(vmRef string) string {
	vmRef = strings.TrimSpace(vmRef)
	if vmRef == "" {
		return ""
	}
	if ref, ok := ParseVMRef(vmRef); ok {
		return ref.Key()
	}
	return NewVMRef("", vmRef).Key()
}
