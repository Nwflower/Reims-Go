package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// SidecarDriver adapts an L3 Sidecar guest driver plugin into the unified
// driver.Driver and optional capability-gated interfaces over JSON-RPC 2.0.
// Because VM processes are spawned via the reverse Host API (`host/vm.spawn`),
// a Sidecar crash or restart never terminates running VMs.
//
// Optional capability interfaces (snapshots, clones, disk resize/optimize,
// suspend/resume, viewer window) are gated by the manifest's declared
// capabilities through the driver.*Of accessors and re-verified on each call.
type SidecarDriver struct {
	contrib plugin.GuestDriverContribution
	sup     *plugin.SidecarSupervisor
}

// NewSidecarDriver constructs a JSON-RPC proxy driver backed by sup.
func NewSidecarDriver(contrib plugin.GuestDriverContribution, sup *plugin.SidecarSupervisor) Driver {
	return &SidecarDriver{contrib: contrib, sup: sup}
}

func (d *SidecarDriver) ID() string                        { return d.contrib.ID }
func (d *SidecarDriver) DisplayName() plugin.LocalizedText { return d.contrib.Name }
func (d *SidecarDriver) RuntimeKind() string               { return d.contrib.RuntimeKind }
func (d *SidecarDriver) RuntimeAPIRange() string           { return d.contrib.RuntimeAPIRange }
func (d *SidecarDriver) Capabilities() []string {
	return append([]string(nil), d.contrib.Capabilities...)
}
func (d *SidecarDriver) CreateSchema() *plugin.SettingsSchema   { return d.contrib.CreateSchema }
func (d *SidecarDriver) SettingsSchema() *plugin.SettingsSchema { return d.contrib.SettingsSchema }

// ConsoleEndpoint is "qmp" unless the manifest asks for a driver console.
func (d *SidecarDriver) ConsoleEndpoint() string {
	if d.contrib.ConsoleEndpoint == "" {
		return "qmp"
	}
	return d.contrib.ConsoleEndpoint
}
func (d *SidecarDriver) PasteCombo() string { return d.contrib.PasteCombo }
func (d *SidecarDriver) Keymap() string     { return d.contrib.Keymap }

var (
	_ Driver             = (*SidecarDriver)(nil)
	_ CreatePlanProvider = (*SidecarDriver)(nil)
	_ ActionDriver       = (*SidecarDriver)(nil)
	_ LogDriver          = (*SidecarDriver)(nil)
	_ PhaseReporter      = (*SidecarDriver)(nil)
	_ DriverMetadata     = (*SidecarDriver)(nil)
	_ SnapshotDriver     = (*SidecarDriver)(nil)
	_ CloneDriver        = (*SidecarDriver)(nil)
	_ DiskDriver         = (*SidecarDriver)(nil)

	_ SuspendDriver          = (*SidecarDriver)(nil)
	_ WindowDriver           = (*SidecarDriver)(nil)
	_ NativeDisplayDriver    = (*SidecarDriver)(nil)
	_ GracefulShutdownDriver = (*SidecarDriver)(nil)
	_ OptimizationAdvisor    = (*SidecarDriver)(nil)
)

func (d *SidecarDriver) ref(name string) VMRef { return VMRef{DriverID: d.contrib.ID, Name: name} }

// normalize pins a VM the Sidecar returned to this driver: its capabilities
// can only narrow the manifest's, invalid endpoints are dropped, and the ssh
// endpoint and SSH port agree.
func (d *SidecarDriver) normalize(vm *VMInfo) {
	vm.DriverID = d.contrib.ID
	if len(vm.Capabilities) == 0 {
		vm.Capabilities = d.Capabilities()
	} else {
		kept := vm.Capabilities[:0:0]
		for _, c := range vm.Capabilities {
			if HasCapability(d.contrib.Capabilities, c) {
				kept = append(kept, c)
			}
		}
		// Never allow an external sidecar instance to strip CapHosted and bypass
		// host PID ownership rules when the manifest declares CapHosted.
		if HasCapability(d.contrib.Capabilities, CapHosted) && !HasCapability(kept, CapHosted) {
			kept = append(kept, CapHosted)
		}
		vm.Capabilities = kept
	}
	if HasCapability(vm.Capabilities, CapHosted) {
		vm.PID = nil
	}
	vm.Endpoints = slices.DeleteFunc(vm.Endpoints, func(ep VMEndpoint) bool { return ValidateEndpoint(ep) != nil })
	SyncSSHEndpoint(vm)
}

func (d *SidecarDriver) List(ctx context.Context) ([]VMInfo, error) {
	var resp struct {
		VMs []VMInfo `json:"vms"`
	}
	if err := d.sup.Call(ctx, "driver/list", nil, &resp); err != nil {
		return nil, err
	}
	for i := range resp.VMs {
		d.normalize(&resp.VMs[i])
	}
	return resp.VMs, nil
}

func (d *SidecarDriver) Show(ctx context.Context, name string) (VMInfo, error) {
	var info VMInfo
	if err := d.sup.Call(ctx, "driver/show", map[string]any{"name": name, "ref": d.ref(name)}, &info); err != nil {
		return VMInfo{}, err
	}
	d.normalize(&info)
	return info, nil
}

// ReadLogs implements LogDriver through `driver/logs`.
func (d *SidecarDriver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	var resp struct {
		Content string `json:"content"`
	}
	if err := d.sup.Call(ctx, "driver/logs", map[string]any{"name": name, "ref": d.ref(name), "serial": serial}, &resp); err != nil {
		return "", err
	}
	return resp.Content, nil
}

// Phase implements PhaseReporter through `driver/phase`.
func (d *SidecarDriver) Phase(ctx context.Context, name string) (string, error) {
	var resp struct {
		Phase string `json:"phase"`
	}
	if err := d.sup.Call(ctx, "driver/phase", map[string]any{"name": name, "ref": d.ref(name)}, &resp); err != nil {
		return "", err
	}
	switch resp.Phase {
	case "", PhaseNormal, PhaseInstaller, PhaseRecovery:
		if resp.Phase == "" {
			return PhaseNormal, nil
		}
		return resp.Phase, nil
	}
	return "", fmt.Errorf("driver %q reported unknown phase %q", d.contrib.ID, resp.Phase)
}

func (d *SidecarDriver) ListSnapshots(ctx context.Context, name string) ([]DiskSnapshot, error) {
	if !HasCapability(d.contrib.Capabilities, CapSnapshot) {
		return nil, fmt.Errorf("driver %q does not support snapshots", d.contrib.ID)
	}
	var resp struct {
		Snapshots []DiskSnapshot `json:"snapshots"`
	}
	if err := d.sup.Call(ctx, "driver/snapshot.list", map[string]any{"name": name, "ref": d.ref(name)}, &resp); err != nil {
		return nil, err
	}
	return resp.Snapshots, nil
}

func (d *SidecarDriver) RunSnapshot(ctx context.Context, name, operation, snapName string, stdout, _ io.Writer) error {
	if !HasCapability(d.contrib.Capabilities, CapSnapshot) {
		return fmt.Errorf("driver %q does not support snapshots", d.contrib.ID)
	}
	switch operation {
	case "create", "restore", "delete":
	default:
		return fmt.Errorf("unknown snapshot operation %q", operation)
	}
	clean, err := ValidateSnapshotName(snapName)
	if err != nil {
		return err
	}
	var resp struct {
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/snapshot."+operation, map[string]any{"name": name, "ref": d.ref(name), "snapshot": clean}, &resp); err != nil {
		return err
	}
	writeLogs(stdout, resp.Logs)
	return nil
}

func (d *SidecarDriver) CloneCoWWithInfo(ctx context.Context, sourceName, cloneName string, stdout, _ io.Writer) (VMInfo, error) {
	if !HasCapability(d.contrib.Capabilities, CapCowClone) {
		return VMInfo{}, fmt.Errorf("driver %q does not support CoW clones", d.contrib.ID)
	}
	var resp struct {
		Directory string   `json:"directory"`
		Logs      []string `json:"logs"`
		VM        *VMInfo  `json:"vm,omitempty"`
	}
	if err := d.sup.Call(ctx, "driver/clone", map[string]any{
		"name": sourceName, "ref": d.ref(sourceName), "clone_name": cloneName, "clone_ref": d.ref(cloneName),
	}, &resp); err != nil {
		return VMInfo{}, err
	}
	writeLogs(stdout, resp.Logs)
	info := VMInfo{Name: cloneName, DriverID: d.contrib.ID, Directory: resp.Directory}
	if resp.VM != nil {
		info = *resp.VM
		if info.Name == "" {
			info.Name = cloneName
		}
		if info.Directory == "" {
			info.Directory = resp.Directory
		}
		d.normalize(&info)
	}
	if resp.Directory == "" {
		return info, nil
	}
	// Stamp ownership only for a folder next to the source VM, never at a
	// path the Sidecar picked freely.
	src, err := d.Show(ctx, sourceName)
	if err != nil || src.Directory == "" {
		return info, nil
	}
	dir := filepath.Clean(resp.Directory)
	if !strings.EqualFold(filepath.Dir(dir), filepath.Dir(filepath.Clean(src.Directory))) {
		return VMInfo{}, fmt.Errorf("sidecar driver returned clone directory %q outside the source VM's folder", resp.Directory)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return info, nil
	}
	if _, err := os.Stat(filepath.Join(dir, OwnerMarkerFile)); err == nil {
		if existing := ReadOwnerDriver(dir); existing != d.contrib.ID {
			return VMInfo{}, fmt.Errorf("refusing to overwrite VM owner marker %q with %q", existing, d.contrib.ID)
		}
	}
	if err := WriteOwnerDriver(dir, d.contrib.ID); err != nil {
		return VMInfo{}, fmt.Errorf("write driver owner marker: %w", err)
	}
	return info, nil
}

func (d *SidecarDriver) ResizeDisk(ctx context.Context, name, newSize string, stdout, _ io.Writer) (DiskResizeResult, error) {
	if !HasCapability(d.contrib.Capabilities, CapResize) {
		return DiskResizeResult{}, fmt.Errorf("driver %q does not support disk resize", d.contrib.ID)
	}
	var resp struct {
		DiskResizeResult
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/disk.resize", map[string]any{"name": name, "ref": d.ref(name), "size": newSize}, &resp); err != nil {
		return DiskResizeResult{}, err
	}
	writeLogs(stdout, resp.Logs)
	return resp.DiskResizeResult, nil
}

func (d *SidecarDriver) CompactDisk(ctx context.Context, name string, stdout, _ io.Writer) (DiskCompactResult, error) {
	if !HasCapability(d.contrib.Capabilities, CapResize) {
		return DiskCompactResult{}, fmt.Errorf("driver %q does not support disk compaction", d.contrib.ID)
	}
	var resp struct {
		DiskCompactResult
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/disk.compact", map[string]any{"name": name, "ref": d.ref(name)}, &resp); err != nil {
		return DiskCompactResult{}, err
	}
	writeLogs(stdout, resp.Logs)
	return resp.DiskCompactResult, nil
}

func (d *SidecarDriver) OptimizeDisk(ctx context.Context, name string, stdout, _ io.Writer) (DiskCompactResult, error) {
	if !HasCapability(d.contrib.Capabilities, CapDiskOptimize) {
		return DiskCompactResult{}, fmt.Errorf("driver %q does not support disk optimization", d.contrib.ID)
	}
	var resp struct {
		DiskCompactResult
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/disk.optimize", map[string]any{"name": name, "ref": d.ref(name)}, &resp); err != nil {
		return DiskCompactResult{}, err
	}
	writeLogs(stdout, resp.Logs)
	return resp.DiskCompactResult, nil
}

func (d *SidecarDriver) Suspend(ctx context.Context, req SuspendRequest) (SuspendResult, error) {
	if !HasCapability(d.contrib.Capabilities, CapSuspend) {
		return SuspendResult{}, fmt.Errorf("driver %q does not support suspend", d.contrib.ID)
	}
	var resp struct {
		VMStateSize int64    `json:"vm_state_size"`
		SavedAt     string   `json:"saved_at"`
		Logs        []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/suspend", map[string]any{"name": req.Ref.Name, "ref": req.Ref}, &resp); err != nil {
		return SuspendResult{}, err
	}
	writeLogs(req.Stdout, resp.Logs)
	return SuspendResult{VMStateSize: resp.VMStateSize, SavedAt: resp.SavedAt}, nil
}

func (d *SidecarDriver) Resume(ctx context.Context, req ResumeRequest) (StartResult, error) {
	if !HasCapability(d.contrib.Capabilities, CapSuspend) {
		return StartResult{}, fmt.Errorf("driver %q does not support resume", d.contrib.ID)
	}
	if vmstart.Headless(ctx) {
		return StartResult{}, fmt.Errorf("headless mode is not supported by driver %q", d.contrib.ID)
	}
	var resp struct {
		Logs      []string                 `json:"logs"`
		PostStart []plugin.PostStartAction `json:"post_start"`
	}
	if err := d.sup.Call(ctx, "driver/resume", map[string]any{
		"name": req.Ref.Name, "ref": req.Ref, "extra_env": req.ExtraEnv,
	}, &resp); err != nil {
		return StartResult{}, err
	}
	writeLogs(req.Stdout, resp.Logs)
	return StartResult{PostStart: resp.PostStart}, nil
}

func (d *SidecarDriver) DiscardSuspend(ctx context.Context, name string) error {
	if !HasCapability(d.contrib.Capabilities, CapSuspend) {
		return fmt.Errorf("driver %q does not support suspend", d.contrib.ID)
	}
	return d.sup.Call(ctx, "driver/discardSuspend", map[string]any{"name": name, "ref": d.ref(name)}, nil)
}

func (d *SidecarDriver) ShowWindow(ctx context.Context, name string) error {
	if !HasCapability(d.contrib.Capabilities, CapWindow) {
		return fmt.Errorf("driver %q does not provide a viewer", d.contrib.ID)
	}
	return d.sup.Call(ctx, "driver/showWindow", map[string]any{"name": name, "ref": d.ref(name)}, nil)
}

func (d *SidecarDriver) EvaluateOptimizations(ctx context.Context, rep host.Report) []host.Optimization {
	if !HasCapability(d.contrib.Capabilities, CapOptimizations) {
		return nil
	}
	var resp struct {
		Optimizations []host.Optimization `json:"optimizations"`
	}
	if err := d.sup.Call(ctx, "driver/optimizations", map[string]any{"host": rep}, &resp); err != nil {
		return nil
	}
	return resp.Optimizations
}

func writeLogs(w io.Writer, lines []string) {
	if w == nil {
		return
	}
	for _, l := range lines {
		_, _ = fmt.Fprintln(w, l)
	}
}

func (d *SidecarDriver) ValidateCreate(ctx context.Context, req CreateRequest) []ValidationIssue {
	var resp struct {
		Issues []ValidationIssue `json:"issues"`
	}
	if err := d.sup.Call(ctx, "driver/validateCreate", req, &resp); err != nil {
		return []ValidationIssue{{Field: "driver", Message: err.Error()}}
	}
	return resp.Issues
}

func (d *SidecarDriver) Create(ctx context.Context, req CreateRequest, stdout, _ io.Writer) error {
	var resp struct {
		Directory string   `json:"directory"`
		Logs      []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/create", req, &resp); err != nil {
		return err
	}
	writeLogs(stdout, resp.Logs)
	if resp.Directory != "" {
		cleanDir := filepath.Clean(resp.Directory)
		// Only stamp ownership inside an existing directory returned for this VM,
		// and refuse to hijack a directory already owned by a different driver.
		if req.Dir != "" {
			cleanReq := filepath.Clean(req.Dir)
			if !strings.EqualFold(cleanDir, cleanReq) && !strings.HasPrefix(strings.ToLower(cleanDir), strings.ToLower(cleanReq+string(os.PathSeparator))) {
				return fmt.Errorf("sidecar driver returned directory %q outside requested %q", resp.Directory, req.Dir)
			}
		}
		if st, err := os.Stat(cleanDir); err == nil && st.IsDir() {
			markerPath := filepath.Join(cleanDir, OwnerMarkerFile)
			if _, mErr := os.Stat(markerPath); mErr == nil {
				if existing := ReadOwnerDriver(cleanDir); existing != d.contrib.ID {
					return fmt.Errorf("refusing to overwrite VM owner marker %q with %q", existing, d.contrib.ID)
				}
			}
			if err := WriteOwnerDriver(cleanDir, d.contrib.ID); err != nil {
				return fmt.Errorf("write driver owner marker: %w", err)
			}
		}
	}
	return nil
}

func (d *SidecarDriver) ValidateSet(ctx context.Context, req SetRequest) []ValidationIssue {
	var resp struct {
		Issues []ValidationIssue `json:"issues"`
	}
	if err := d.sup.Call(ctx, "driver/validateSet", req, &resp); err != nil {
		return []ValidationIssue{{Field: "driver", Message: err.Error()}}
	}
	return resp.Issues
}

func (d *SidecarDriver) Set(ctx context.Context, req SetRequest, stdout, _ io.Writer) error {
	var resp struct {
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/set", req, &resp); err != nil {
		return err
	}
	writeLogs(stdout, resp.Logs)
	return nil
}

func (d *SidecarDriver) Start(ctx context.Context, req StartRequest) (StartResult, error) {
	if vmstart.Headless(ctx) {
		return StartResult{}, fmt.Errorf("headless mode is not supported by driver %q", d.contrib.ID)
	}
	var resp struct {
		Logs      []string                 `json:"logs"`
		PostStart []plugin.PostStartAction `json:"post_start"`
	}
	payload := map[string]any{"name": req.Ref.Name, "ref": req.Ref, "intents": req.Intents}
	if err := d.sup.Call(ctx, "driver/start", payload, &resp); err != nil {
		return StartResult{}, err
	}
	writeLogs(req.Stdout, resp.Logs)
	return StartResult{PostStart: resp.PostStart}, nil
}

func (d *SidecarDriver) Stop(ctx context.Context, name string, force bool, stdout, _ io.Writer) error {
	var resp struct {
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/stop", map[string]any{"name": name, "force": force}, &resp); err != nil {
		return err
	}
	writeLogs(stdout, resp.Logs)
	return nil
}

func (d *SidecarDriver) Delete(ctx context.Context, name string, keepFiles bool, stdout, _ io.Writer) error {
	var resp struct {
		Logs []string `json:"logs"`
	}
	if err := d.sup.Call(ctx, "driver/delete", map[string]any{"name": name, "keep_files": keepFiles}, &resp); err != nil {
		return err
	}
	writeLogs(stdout, resp.Logs)
	return nil
}

func (d *SidecarDriver) InvokeAction(ctx context.Context, vmName, action string, params map[string]any) (any, error) {
	var resp any
	err := d.sup.Call(ctx, "driver/invokeAction", map[string]any{
		"vm_name": vmName,
		"action":  action,
		"params":  params,
	}, &resp)
	return resp, err
}

// DisplayState implements NativeDisplayDriver through `driver/displayState`,
// gated by CapNativeDisplay in the manifest's declared capabilities (D3).
// Any plugin-reported DisplayPID is kernel-verified against the sidecar's
// supervised process tree and live creation time before exposure to host hooks.
func (d *SidecarDriver) DisplayState(ctx context.Context, name string) (NativeDisplayState, error) {
	if !HasCapability(d.contrib.Capabilities, CapNativeDisplay) {
		return NativeDisplayState{}, fmt.Errorf("driver %q does not support native display", d.contrib.ID)
	}
	var state NativeDisplayState
	if err := d.sup.Call(ctx, "driver/displayState", map[string]any{"name": name, "ref": d.ref(name)}, &state); err != nil {
		return NativeDisplayState{}, err
	}
	if state.DisplayPID != 0 {
		owned := d.sup != nil && d.sup.OwnsProcess(state.DisplayPID)
		curCT, ctOK := host.ProcessCreateTime(state.DisplayPID)
		if !owned || state.ProcessCreateTime == 0 || !ctOK || curCT != state.ProcessCreateTime {
			state.DisplayPID = 0
			state.ProcessCreateTime = 0
			state.HWND = 0
		}
	}
	return state, nil
}

// SetFullscreen implements NativeDisplayDriver through `driver/setFullscreen`.
func (d *SidecarDriver) SetFullscreen(ctx context.Context, name string, fullscreen bool) (bool, error) {
	if !HasCapability(d.contrib.Capabilities, CapNativeDisplay) {
		return false, fmt.Errorf("driver %q does not support native display", d.contrib.ID)
	}
	var resp struct {
		Fullscreen bool `json:"fullscreen"`
	}
	payload := map[string]any{"name": name, "ref": d.ref(name), "fullscreen": fullscreen}
	if err := d.sup.Call(ctx, "driver/setFullscreen", payload, &resp); err != nil {
		return false, err
	}
	return resp.Fullscreen, nil
}

// FocusDisplay implements NativeDisplayDriver through `driver/focusDisplay`.
func (d *SidecarDriver) FocusDisplay(ctx context.Context, name string) error {
	if !HasCapability(d.contrib.Capabilities, CapNativeDisplay) {
		return fmt.Errorf("driver %q does not support native display", d.contrib.ID)
	}
	return d.sup.Call(ctx, "driver/focusDisplay", map[string]any{"name": name, "ref": d.ref(name)}, nil)
}

// RequestGracefulShutdown implements GracefulShutdownDriver without forced escalation.
func (d *SidecarDriver) RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error {
	if !HasCapability(d.contrib.Capabilities, CapGracefulShutdown) {
		return fmt.Errorf("driver %q does not support separated graceful shutdown", d.contrib.ID)
	}
	var resp struct {
		TimedOut  bool   `json:"timed_out"`
		ErrorCode string `json:"error_code"`
	}
	payload := map[string]any{
		"name":            name,
		"ref":             d.ref(name),
		"wait_timeout_ms": waitTimeout.Milliseconds(),
	}
	if err := d.sup.Call(ctx, "driver/requestGracefulShutdown", payload, &resp); err != nil {
		return err
	}
	if resp.TimedOut || resp.ErrorCode == "timed_out" {
		return ErrGracefulShutdownTimeout
	}
	return nil
}

// ForceStop implements GracefulShutdownDriver with strict non-zero expectedSessionGen validation.
func (d *SidecarDriver) ForceStop(ctx context.Context, name string, expectedSessionGen uint64) error {
	if !HasCapability(d.contrib.Capabilities, CapGracefulShutdown) {
		return fmt.Errorf("driver %q does not support generation-checked force stop", d.contrib.ID)
	}
	if expectedSessionGen == 0 {
		return fmt.Errorf("%w: expected non-zero session generation", ErrSessionGenerationMismatch)
	}
	var resp struct {
		OK        bool   `json:"ok"`
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	}
	payload := map[string]any{
		"name":                 name,
		"ref":                  d.ref(name),
		"expected_session_gen": expectedSessionGen,
	}
	if err := d.sup.Call(ctx, "driver/forceStop", payload, &resp); err != nil {
		return err
	}
	if resp.ErrorCode == "session_gen_mismatch" {
		if resp.Message != "" {
			return fmt.Errorf("%w: %s", ErrSessionGenerationMismatch, resp.Message)
		}
		return ErrSessionGenerationMismatch
	}
	if resp.ErrorCode != "" {
		return errors.New(resp.ErrorCode + ": " + resp.Message)
	}
	return nil
}

// CreatePlan implements CreatePlanProvider through `driver/createPlan`, gated
// by CapCreatePlan in the manifest's declared capabilities (D3).
func (d *SidecarDriver) CreatePlan(ctx context.Context, in CreatePlanInput) (CreatePlanSpec, error) {
	if !HasCapability(d.contrib.Capabilities, CapCreatePlan) {
		return CreatePlanSpec{}, fmt.Errorf("driver %q does not support create plans", d.contrib.ID)
	}
	// Send only a minimal readiness/capacity projection to external sidecars;
	// never leak full host report details or cross-driver VM names (M8).
	projectedHost := host.Report{
		OS:          in.Host.OS,
		Arch:        in.Host.Arch,
		LogicalCPUs: in.Host.LogicalCPUs,
		TotalRAMGB:  in.Host.TotalRAMGB,
		WHPX:        in.Host.WHPX,
		WSL:         in.Host.WSL,
	}
	var spec CreatePlanSpec
	payload := map[string]any{
		"driver_id":   d.contrib.ID,
		"source_mode": in.SourceMode,
		"distro":      in.Distro,
		"host":        projectedHost,
		"locale":      in.Locale,
	}
	if err := d.sup.Call(ctx, "driver/createPlan", payload, &spec); err != nil {
		return CreatePlanSpec{}, err
	}
	return spec, nil
}
