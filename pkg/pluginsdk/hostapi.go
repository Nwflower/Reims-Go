package pluginsdk

import (
	"context"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// SpawnVMProcess requests Reims-Go to spawn a VM process outside the Sidecar's Job Object.
func (s *Server) SpawnVMProcess(ctx context.Context, vmName, exePath string, args []string, workDir string, env []string) (int, error) {
	var resp struct {
		PID int `json:"pid"`
	}
	err := s.CallHost(ctx, "host/vm.spawn", map[string]any{
		"vm_name":  vmName,
		"exe_path": exePath,
		"args":     args,
		"work_dir": workDir,
		"env":      env,
	}, &resp)
	return resp.PID, err
}

// VMRef identifies a VM by its owning driver and name. Two drivers may own VMs
// with the same name, so a Sidecar with several drivers always sends the ref.
type VMRef = pluginproto.VMRef

// GuestOSInfo describes the guest operating system (family is one of
// "macos", "linux", "windows", "android").
type GuestOSInfo = pluginproto.GuestOSInfo

// VMEndpoint is one way to reach a guest. Kind is one of "ssh", "wsl", "rdp",
// "vmconnect" and "adb"; the host runs a fixed command per kind.
type VMEndpoint = pluginproto.VMEndpoint

// VMStateReport is the payload of `host/vm.reportState`.
type VMStateReport = pluginproto.ReportedVMState

// SpawnVMProcessWithRef spawns a VM process owned by ref. The host puts the
// process and every child it starts into one per-VM job, so monitoring,
// affinity and window lookup cover the whole tree.
func (s *Server) SpawnVMProcessWithRef(ctx context.Context, ref VMRef, exePath string, args []string, workDir string, env []string) (int, error) {
	var resp struct {
		PID int `json:"pid"`
	}
	err := s.CallHost(ctx, "host/vm.spawn", map[string]any{
		"ref":      ref,
		"vm_name":  ref.Name,
		"exe_path": exePath,
		"args":     args,
		"work_dir": workDir,
		"env":      env,
	}, &resp)
	return resp.PID, err
}

// StopVMProcessByRef terminates every process of ref's VM job.
func (s *Server) StopVMProcessByRef(ctx context.Context, ref VMRef) error {
	return s.CallHost(ctx, "host/vm.stop", map[string]any{"ref": ref}, nil)
}

// IsVMProcessRunningByRef reports whether ref's VM job still has a process.
func (s *Server) IsVMProcessRunningByRef(ctx context.Context, ref VMRef) (bool, error) {
	var resp struct {
		Running bool `json:"running"`
	}
	err := s.CallHost(ctx, "host/vm.isRunning", map[string]any{"ref": ref}, &resp)
	return resp.Running, err
}

// ReportVMState pushes the state of a VM the driver owns to the host.
func (s *Server) ReportVMState(ctx context.Context, report VMStateReport) error {
	return s.CallHost(ctx, "host/vm.reportState", report, nil)
}

// MaterializeSecretRequest asks the host to fill Template with a secret
// setting and write the result to Dest inside the VM's folder. Format is
// "raw" (default), "xml" or "base64-utf16le"; Template must hold {{secret}}.
type MaterializeSecretRequest struct {
	Setting  string `json:"setting"`
	Ref      VMRef  `json:"ref"`
	Template string `json:"template"`
	Dest     string `json:"dest"`
	Format   string `json:"format,omitempty"`
}

// MaterializeSecret has the host write a file containing a secret setting and
// returns its path. The plugin never sees the secret itself.
func (s *Server) MaterializeSecret(ctx context.Context, req MaterializeSecretRequest) (string, error) {
	var resp struct {
		Path string `json:"path"`
	}
	err := s.CallHost(ctx, "host/secret.materialize", req, &resp)
	return resp.Path, err
}

// DownloadRequest asks the host to download URL to Dest. The plugin must
// declare a `net:` permission for the URL's origin (HTTPS, or HTTP for
// loopback). Dest is relative to the plugin's data folder, or an absolute path
// inside it or inside a VM root the plugin's driver declared. The host verifies
// every file, so SHA256 or SHA256URL (with SHA256Name selecting a line) is
// required.
type DownloadRequest struct {
	URL               string `json:"url"`
	SHA256            string `json:"sha256,omitempty"`
	SHA256URL         string `json:"sha256_url,omitempty"`
	SHA256Name        string `json:"sha256_name,omitempty"`
	Dest              string `json:"dest"`
	Size              int64  `json:"size,omitempty"`
	Label             string `json:"label,omitempty"`
	ConnectTimeoutMS  int    `json:"connect_timeout_ms,omitempty"`
	StallTimeoutMS    int    `json:"stall_timeout_ms,omitempty"`
	AllowCustomMirror bool   `json:"allow_custom_mirror,omitempty"`
}

// DownloadEvent is the payload of the host's `download/progress` notification.
// Status is "running", "done", "failed" or "canceled".
type DownloadEvent struct {
	ID      string  `json:"id"`
	Status  string  `json:"status"`
	Done    int64   `json:"done"`
	Total   int64   `json:"total"`
	Percent float64 `json:"percent"`
	Path    string  `json:"path,omitempty"`
	Error   string  `json:"error,omitempty"`
}

// StartDownload has the host download a file in the background, with progress
// in the host's task list. It returns the download ID that
// `download/progress` notifications carry.
func (s *Server) StartDownload(ctx context.Context, req DownloadRequest) (string, error) {
	var resp struct {
		ID string `json:"id"`
	}
	err := s.CallHost(ctx, "host/download.start", req, &resp)
	return resp.ID, err
}

// CancelDownload stops one of this plugin's downloads.
func (s *Server) CancelDownload(ctx context.Context, id string) error {
	return s.CallHost(ctx, "host/download.cancel", map[string]any{"id": id}, nil)
}

// ElevationResult is returned by `host/elevate.request` after the user
// confirms both the host dialog and the Windows UAC prompt.
type ElevationResult struct {
	OK             bool   `json:"ok"`
	Action         string `json:"action"`
	ExitCode       int    `json:"exit_code,omitempty"`
	RebootRequired bool   `json:"reboot_required,omitempty"`
	LogoffRequired bool   `json:"logoff_required,omitempty"`
}

// RequestElevation asks the host to run one whitelisted Windows elevation
// action (`hyperv.enable`, `hyperv.addAdminGroup`, or `sandbox.enable`)
// after explicit user confirmation in the desktop window and Windows UAC.
func (s *Server) RequestElevation(ctx context.Context, action string) (ElevationResult, error) {
	var resp ElevationResult
	err := s.CallHost(ctx, "host/elevate.request", map[string]any{"action": action}, &resp)
	return resp, err
}

// DiscardSecret deletes the files the host materialized for ref's VM, or only
// path when it is set. It returns how many files were removed.
func (s *Server) DiscardSecret(ctx context.Context, ref VMRef, path string) (int, error) {
	var resp struct {
		Removed int `json:"removed"`
	}
	err := s.CallHost(ctx, "host/secret.discard", map[string]any{"ref": ref, "path": path}, &resp)
	return resp.Removed, err
}

// StopVMProcess requests Reims-Go to terminate a host-managed VM process.
func (s *Server) StopVMProcess(ctx context.Context, pid int) error {
	return s.CallHost(ctx, "host/vm.stop", map[string]any{"pid": pid}, nil)
}

// IsVMProcessRunning queries whether a host-managed VM process is still alive.
func (s *Server) IsVMProcessRunning(ctx context.Context, pid int) (bool, error) {
	var resp struct {
		Running bool `json:"running"`
	}
	err := s.CallHost(ctx, "host/vm.isRunning", map[string]any{"pid": pid}, &resp)
	return resp.Running, err
}

// Notify requests a host UI notification (requires ui:notify permission).
func (s *Server) Notify(ctx context.Context, title, body string) error {
	return s.CallHost(ctx, "host/notify", map[string]any{"title": title, "body": body}, nil)
}

// ConfirmRequest asks the host to show a native confirmation dialog.
type ConfirmRequest struct {
	Title                string `json:"title"`
	Message              string `json:"message"`
	ConfirmLabel         string `json:"confirm_label,omitempty"`
	CancelLabel          string `json:"cancel_label,omitempty"`
	Danger               bool   `json:"danger,omitempty"`
	VM                   string `json:"vm,omitempty"`
	ProtectedPhase       string `json:"protected_phase,omitempty"`
	AllowDurationChoice  bool   `json:"allow_duration_choice,omitempty"`
	DefaultDurationMin   int    `json:"default_duration_minutes,omitempty"`
	PreferUntilPhaseExit bool   `json:"prefer_until_phase_exit,omitempty"`
}

// ConfirmResult reports the user's answer to a host confirmation dialog.
type ConfirmResult struct {
	Approved        bool   `json:"approved"`
	DurationMinutes int    `json:"duration_minutes,omitempty"`
	UntilPhaseExit  bool   `json:"until_phase_exit,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// Confirm displays a native host confirmation dialog and waits for the user.
func (s *Server) Confirm(ctx context.Context, req ConfirmRequest) (ConfirmResult, error) {
	var resp ConfirmResult
	err := s.CallHost(ctx, "host/ui.confirm", req, &resp)
	return resp, err
}

// SessionBeginRequest opens a visible remote-control session on a VM.
type SessionBeginRequest struct {
	VM                        string `json:"vm"`
	Label                     string `json:"label,omitempty"`
	Stage                     string `json:"stage,omitempty"`
	TakeoverPolicy            string `json:"takeover_policy,omitempty"` // "" | "auto" | "manual" | "lock"
	RequestProtectedPhaseAuth bool   `json:"request_protected_phase_auth,omitempty"`
	PreferUntilPhaseExit      bool   `json:"prefer_until_phase_exit,omitempty"`
}

// SessionUpdateRequest updates the visible stage/status shown in the host overlay and VM page.
type SessionUpdateRequest struct {
	VM            string `json:"vm"`
	Stage         string `json:"stage,omitempty"`
	Status        string `json:"status,omitempty"`
	Message       string `json:"message,omitempty"`
	PausedForUser *bool  `json:"paused_for_user,omitempty"`
}

// BeginSession starts a visible Agent/automation session on req.VM.
func (s *Server) BeginSession(ctx context.Context, req SessionBeginRequest) error {
	return s.CallHost(ctx, "host/session.begin", req, nil)
}

// UpdateSession updates the visible progress state of an active session.
func (s *Server) UpdateSession(ctx context.Context, req SessionUpdateRequest) error {
	return s.CallHost(ctx, "host/session.update", req, nil)
}

// EndSession ends the visible Agent/automation session on vm.
func (s *Server) EndSession(ctx context.Context, vm string) error {
	return s.CallHost(ctx, "host/session.end", map[string]any{"vm": vm}, nil)
}

// ScreenshotRegion crops a framebuffer capture in source pixel coordinates.
type ScreenshotRegion struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ScreenshotRequest requests a full or cropped frame from a VM console.
type ScreenshotRequest struct {
	VM      string            `json:"vm"`
	Region  *ScreenshotRegion `json:"region,omitempty"`
	MaxEdge *int              `json:"max_edge,omitempty"` // nil = default (1280 full, native cropped); 0 = native unscaled
	Format  string            `json:"format,omitempty"`   // "jpeg" | "png"
}

// ScreenshotResult is the payload returned by `host/console.screenshot`.
type ScreenshotResult struct {
	MimeType     string            `json:"mime_type"`
	Width        int               `json:"width"`
	Height       int               `json:"height"`
	SourceWidth  int               `json:"source_width"`
	SourceHeight int               `json:"source_height"`
	Region       *ScreenshotRegion `json:"region,omitempty"`
	Blank        bool              `json:"blank"`
	Data         string            `json:"data"`
}

// ConsoleScreenshot captures a full or cropped console screenshot.
func (s *Server) ConsoleScreenshot(ctx context.Context, req ScreenshotRequest) (ScreenshotResult, error) {
	var resp ScreenshotResult
	err := s.CallHost(ctx, "host/console.screenshot", req, &resp)
	return resp, err
}

// ConsolePointerRequest sends one pointer event to a VM console.
type ConsolePointerRequest struct {
	VM         string `json:"vm"`
	Action     string `json:"action"` // move | click | button | scroll
	X          int    `json:"x,omitempty"`
	Y          int    `json:"y,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Button     string `json:"button,omitempty"`
	Down       *bool  `json:"down,omitempty"`
	Delta      int    `json:"delta,omitempty"`
	Horizontal bool   `json:"horizontal,omitempty"`
}

// ConsolePointer sends a pointer action to a VM console.
func (s *Server) ConsolePointer(ctx context.Context, req ConsolePointerRequest) error {
	return s.CallHost(ctx, "host/console.pointer", req, nil)
}

// ConsoleKey sends a key press with optional modifiers to a VM console.
func (s *Server) ConsoleKey(ctx context.Context, vm, key string, modifiers ...string) error {
	return s.CallHost(ctx, "host/console.key", map[string]any{
		"vm":        vm,
		"key":       key,
		"modifiers": modifiers,
	}, nil)
}

// ConsoleType types UTF-8 text into a VM console.
func (s *Server) ConsoleType(ctx context.Context, vm, text string) (int, error) {
	var resp struct {
		Characters int `json:"characters"`
	}
	err := s.CallHost(ctx, "host/console.type", map[string]any{"vm": vm, "text": text}, &resp)
	return resp.Characters, err
}

// ConsoleTypeSecret types a DPAPI-protected per-VM secret setting without trailing Enter.
func (s *Server) ConsoleTypeSecret(ctx context.Context, vm, setting string) (int, error) {
	var resp struct {
		Characters int `json:"characters"`
	}
	err := s.CallHost(ctx, "host/console.typeSecret", map[string]any{"vm": vm, "setting": setting}, &resp)
	return resp.Characters, err
}

// FinishInstallVM invokes the VM driver's finish_install action (eject installer,
// remove REIMSHELP, enable network, upgrade AHCI->NVMe; never mounts REIMSTOOLS).
func (s *Server) FinishInstallVM(ctx context.Context, vm string) (map[string]any, error) {
	var resp map[string]any
	err := s.CallHost(ctx, "host/vm.finishInstall", map[string]any{"vm": vm}, &resp)
	return resp, err
}

// RestartVM cleanly stops, waits for exit & memory reclaim, and restarts a VM.
func (s *Server) RestartVM(ctx context.Context, vm string) (map[string]any, error) {
	var resp map[string]any
	err := s.CallHost(ctx, "host/vm.restart", map[string]any{"vm": vm}, &resp)
	return resp, err
}

// TelemetryMilestone is one parsed boot/runtime milestone from serial/QEMU logs.
type TelemetryMilestone struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
	At    string `json:"at"`
}

// VMTelemetry is the redacted read-only snapshot returned by `host/vm.telemetry`.
type VMTelemetry struct {
	VM              string               `json:"vm"`
	State           string               `json:"state"`
	Phase           string               `json:"phase"`
	PID             int                  `json:"pid"`
	BootMilestones  []TelemetryMilestone `json:"boot_milestones,omitempty"`
	QemuErrors      []string             `json:"qemu_errors,omitempty"`
	DiskBytes       int64                `json:"disk_bytes"`
	DiskDeltaBytes  int64                `json:"disk_delta_bytes"`
	CPUPercent      float64              `json:"cpu_percent"`
	ColdRebootCount int                  `json:"cold_reboot_count"`
	UpdatedAt       string               `json:"updated_at,omitempty"`
}

// VMTelemetry queries structured, redacted runtime telemetry for vm.
func (s *Server) VMTelemetry(ctx context.Context, vm string) (VMTelemetry, error) {
	var resp VMTelemetry
	err := s.CallHost(ctx, "host/vm.telemetry", map[string]any{"vm": vm}, &resp)
	return resp, err
}
