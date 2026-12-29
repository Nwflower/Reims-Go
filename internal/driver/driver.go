// Package driver defines the generic guest VM driver contract and router.
package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// BuiltinReimsMacOSDriverID is the default driver for all unmarked/existing VMs.
	BuiltinReimsMacOSDriverID = "builtin.driver.reims-macos"
	// BuiltinStambhaDriverID is the ARM64 macOS driver's persisted ID.
	BuiltinStambhaDriverID = "builtin.driver.stambha"
	// OwnerMarkerFile persists the owning driver ID inside a VM directory.
	OwnerMarkerFile = ".reims-go-driver"
)

// Standard VM capability bits (§5.3). UI and CLI gate actions by these bits.
const (
	CapSnapshot      = "snapshot"
	CapCowClone      = "cow_clone"
	CapResize        = "resize"
	CapDiskOptimize  = "disk_optimize"
	CapOptimizations = "optimizations"
	CapQMP           = "qmp"
	CapSSH           = "ssh"
	CapGuestTools    = "guest_tools"
	CapAffinity      = "affinity"
	CapOpenCore      = "opencore"
	CapRecovery      = "recovery"
	CapCloudInit     = "cloud_init"
	CapUEFIISO       = "uefi_iso"
	CapSuspend       = "suspend"

	// CapHosted marks VMs the driver runs itself: the host does not spawn,
	// watch, pin or window-manage a process for them.
	CapHosted           = "hosted"
	CapWindow           = "window" // a hosted driver can bring its own viewer forward
	CapNativeDisplay    = "native_display"
	CapGracefulShutdown = "graceful_shutdown"
	CapConsole          = "console"
	CapTPM              = "tpm"
	CapRDP              = "rdp"
	CapADB              = "adb"
	CapUnattended       = "unattended"
	CapCreatePlan       = "create_plan"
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

// SupportsCapability is HasCapability for a listed VM. A list that carries no
// capabilities comes from reims-ctl, whose VMs support everything.
func SupportsCapability(caps []string, capability string) bool {
	return len(caps) == 0 || HasCapability(caps, capability)
}

// IsHosted reports whether caps marks a driver-hosted VM.
func IsHosted(caps []string) bool { return HasCapability(caps, CapHosted) }

// Guest OS families reported in GuestOSInfo.Family.
const (
	GuestFamilyMacOS   = "macos"
	GuestFamilyLinux   = "linux"
	GuestFamilyWindows = "windows"
	GuestFamilyAndroid = "android"
)

// GuestOSInfo describes the guest operating system of a VM.
type GuestOSInfo struct {
	Family  string `json:"family,omitempty"`
	Distro  string `json:"distro,omitempty"`
	Version string `json:"version,omitempty"`
	Arch    string `json:"arch,omitempty"`
}

// Guest phases reported by PhaseReporter and VMInfo.Phase.
const (
	PhaseNormal    = "normal"
	PhaseInstaller = "installer"
	PhaseRecovery  = "recovery"
)

// PhaseReporter is an optional interface for drivers that can tell whether a
// VM is in its normal, installer or recovery phase.
type PhaseReporter interface {
	Phase(ctx context.Context, name string) (string, error)
}

// InstallSupervisor is an optional interface for drivers that supervise
// multi-boot guest installations across process restarts.
type InstallSupervisor interface {
	NeedsContinuation(name string) (bool, error)
	NeedsAutoContinue(name string) (bool, error)
	SuperviseInstall(ctx context.Context, name string, opts SuperviseOptions) error
}

// DriverMetadata is an optional interface exposing manifest-level console
// metadata of a driver.
type DriverMetadata interface {
	ConsoleEndpoint() string
	PasteCombo() string
	Keymap() string
}

// ValidationIssue reports a field-level validation error before Create/Set.
type ValidationIssue struct {
	Field   string         `json:"field"`
	Code    string         `json:"code,omitempty"`
	Params  map[string]any `json:"params,omitempty"`
	Message string         `json:"message"`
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

// VMInfo is the generic cross-driver VM model (§5.3).
type VMInfo struct {
	Name              string         `json:"name"`
	DriverID          string         `json:"driver_id"`
	DriverName        string         `json:"driver_name,omitempty"`
	State             string         `json:"state"` // "stopped" | "running" | "broken" | "driver_unavailable"
	Headless          bool           `json:"headless,omitempty"`
	PID               *int           `json:"pid,omitempty"`
	CPUs              int            `json:"cpus,omitempty"`
	Memory            string         `json:"memory,omitempty"`
	DiskSummary       string         `json:"disk_summary,omitempty"`
	DiskPath          string         `json:"disk_path,omitempty"`
	Directory         string         `json:"directory,omitempty"`
	Network           bool           `json:"network,omitempty"`
	SSHPort           int            `json:"ssh_port,omitempty"`
	Capabilities      []string       `json:"capabilities,omitempty"`
	DriverData        map[string]any `json:"driver_data,omitempty"`
	DriverUnavailable bool           `json:"driver_unavailable,omitempty"`
	GuestOS           *GuestOSInfo   `json:"guest_os,omitempty"`
	Phase             string         `json:"phase,omitempty"`
	// Ready tells whether the guest finished booting; nil means unknown.
	Ready     *bool        `json:"ready,omitempty"`
	Endpoints []VMEndpoint `json:"endpoints,omitempty"`
	// ListIncludesSession opts a driver/list row into skipping driver/show.
	// The row must include the same live session details as Show, including
	// readiness and endpoints. Older sidecars omit it and retain the fallback.
	ListIncludesSession bool `json:"list_includes_session,omitempty"`
}

// DriverSummary exposes metadata and schemas for the creation wizard and UI.
type DriverSummary struct {
	ID                string                 `json:"id"`
	Name              plugin.LocalizedText   `json:"name"`
	RuntimeKind       string                 `json:"runtime_kind"`
	RuntimeAPIRange   string                 `json:"runtime_api_range,omitempty"`
	Capabilities      []string               `json:"capabilities,omitempty"`
	CreateSchema      *plugin.SettingsSchema `json:"create_schema,omitempty"`
	SettingsSchema    *plugin.SettingsSchema `json:"settings_schema,omitempty"`
	Builtin           bool                   `json:"builtin,omitempty"`
	FilePickerAllowed bool                   `json:"file_picker_allowed,omitempty"`
	ConsoleEndpoint   string                 `json:"console_endpoint,omitempty"`
	PasteCombo        string                 `json:"paste_combo,omitempty"`
	Keymap            string                 `json:"keymap,omitempty"`
}

// CreateRequest is a driver-agnostic VM creation request.
type CreateRequest struct {
	DriverID string         `json:"driver_id"`
	Name     string         `json:"name"`
	Dir      string         `json:"dir,omitempty"`
	Options  map[string]any `json:"options,omitempty"`
}

// SetRequest is a driver-agnostic VM settings update request.
type SetRequest struct {
	Name    string         `json:"name"`
	Changes map[string]any `json:"changes,omitempty"`
}

// StartRequest carries a VM reference, third-party start intents and log sinks.
// Disk preparation belongs to the driver and runs only after hooks have finished.
type StartRequest struct {
	Ref           VMRef
	Intents       []plugin.StartIntent
	ActivePlugins map[string]bool
	Stdout        io.Writer
	Stderr        io.Writer
}

// StartResult contains host-controlled actions to run after a successful start.
type StartResult struct {
	PostStart              []plugin.PostStartAction
	NativeWindowAspectLock bool
}

// Driver is the core contract implemented by both builtin.driver.reims-macos
// and external L3 Sidecar guest drivers (such as Linux) (§5.3).
type Driver interface {
	ID() string
	DisplayName() plugin.LocalizedText
	RuntimeKind() string
	RuntimeAPIRange() string
	Capabilities() []string
	CreateSchema() *plugin.SettingsSchema
	SettingsSchema() *plugin.SettingsSchema

	List(ctx context.Context) ([]VMInfo, error)
	Show(ctx context.Context, name string) (VMInfo, error)
	ValidateCreate(ctx context.Context, req CreateRequest) []ValidationIssue
	Create(ctx context.Context, req CreateRequest, stdout, stderr io.Writer) error
	ValidateSet(ctx context.Context, req SetRequest) []ValidationIssue
	Set(ctx context.Context, req SetRequest, stdout, stderr io.Writer) error
	Start(ctx context.Context, req StartRequest) (StartResult, error)
	Stop(ctx context.Context, name string, force bool, stdout, stderr io.Writer) error
	Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error
}

// OptimizationAdvisor lets a driver add guest/runtime-specific recommendations
// to the host's generic facts. Startup preparation remains in the same driver.
type OptimizationAdvisor interface {
	EvaluateOptimizations(context.Context, host.Report) []host.Optimization
}

// ActionDriver is an optional interface for driver-specific commands (snapshots,
// clones, custom actions) (§5.3).
type ActionDriver interface {
	InvokeAction(ctx context.Context, vmName, action string, params map[string]any) (any, error)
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

// GracefulShutdownDriver separates non-killing graceful ACPI/guest shutdown
// requests from explicit user-confirmed, session-generation-bound force stops.
type GracefulShutdownDriver interface {
	RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error
	ForceStop(ctx context.Context, name string, expectedSessionGen uint64) error
}

// WindowDriver lets a hosted driver bring its own guest viewer forward.
type WindowDriver interface {
	ShowWindow(context.Context, string) error
}

// LogDriver exposes driver-owned serial and QEMU logs.
type LogDriver interface {
	ReadLogs(context.Context, string, bool) (string, error)
}

// SuspendProgress reports incremental progress while saving VM execution state.
type SuspendProgress struct {
	Status      string
	Transferred int64
	Remaining   int64
	Total       int64
}

// SuspendRequest carries a VM reference, optional progress callback, and log sinks.
type SuspendRequest struct {
	Ref      VMRef
	Progress func(SuspendProgress)
	Stdout   io.Writer
	Stderr   io.Writer
}

// SuspendResult describes the saved suspend snapshot produced by Suspend.
type SuspendResult struct {
	VMStateSize int64
	SavedAt     string
}

// ResumeRequest carries a VM reference, host-side process environment overrides,
// and log sinks for restoring a suspended VM.
type ResumeRequest struct {
	Ref      VMRef
	ExtraEnv []string
	Stdout   io.Writer
	Stderr   io.Writer
}

// SuspendDriver is an optional interface for drivers that support saving and
// restoring live VM execution state across host restarts.
type SuspendDriver interface {
	Suspend(ctx context.Context, req SuspendRequest) (SuspendResult, error)
	Resume(ctx context.Context, req ResumeRequest) (StartResult, error)
	DiscardSuspend(ctx context.Context, name string) error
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

// ReadOwnerDriver returns the owning driver ID recorded in `<vmDir>/.reims-go-driver`.
// Unmarked legacy VMs automatically belong to builtin.driver.reims-macos (§5.3).
func ReadOwnerDriver(vmDir string) string {
	if strings.TrimSpace(vmDir) == "" {
		return CanonicalDriverID(BuiltinReimsMacOSDriverID)
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, OwnerMarkerFile))
	if err != nil {
		return CanonicalDriverID(BuiltinReimsMacOSDriverID)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return CanonicalDriverID(BuiltinReimsMacOSDriverID)
	}
	return CanonicalDriverID(id)
}

// WriteOwnerDriver records driverID in `<vmDir>/.reims-go-driver`.
func WriteOwnerDriver(vmDir, driverID string) error {
	if strings.TrimSpace(vmDir) == "" || strings.TrimSpace(driverID) == "" {
		return nil
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(vmDir, OwnerMarkerFile), []byte(strings.TrimSpace(driverID)+"\n"), 0o644)
}

// WriteVMRecord atomically replaces a driver's local JSON record in its VM directory.
func WriteVMRecord(vmDir, name string, value any) error {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return fmt.Errorf("invalid VM record name %q", name)
	}
	return atomicfile.WriteJSON(filepath.Join(vmDir, name), value, 0o600)
}
