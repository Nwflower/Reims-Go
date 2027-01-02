package startprep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

var (
	// ErrFyRunRunning indicates a live managed FyRun process owns the VM.
	ErrFyRunRunning = errors.New("VM is currently running under FyRun")
	// ErrLegacyQEMURunning indicates a live legacy QEMU process (qemu.pid) owns the VM.
	ErrLegacyQEMURunning = errors.New("VM is currently running under legacy QEMU")
	// ErrLegacySuspended indicates legacy QEMU suspend artifacts exist on disk.
	ErrLegacySuspended = errors.New("VM has a legacy QEMU suspend state")
)

// MutationState reports active runtime processes and legacy suspend artifacts
// detected inside a VM directory.
type MutationState struct {
	FyRunRunning      bool
	FyRunState        fyrun.RuntimeState
	LegacyQEMURunning bool
	LegacyQEMUPID     int
	GoSuspended       bool
	CTLSuspended      bool
	CTLSuspendedPart  bool
	ResumePending     bool
	LegacyState       registry.LegacyState
}

// Running reports whether either a managed FyRun process or a legacy QEMU
// process is currently active for the VM.
func (s MutationState) Running() bool {
	return s.FyRunRunning || s.LegacyQEMURunning
}

// Suspended reports whether any legacy QEMU suspend format (Go or ctl,
// including partial saves or interrupted resumes) exists on disk.
func (s MutationState) Suspended() bool {
	return s.GoSuspended || s.CTLSuspended || s.CTLSuspendedPart || s.ResumePending
}

// SuspendFormats lists the human-readable legacy suspend artifacts found.
func (s MutationState) SuspendFormats() []string {
	var out []string
	if s.GoSuspended {
		out = append(out, "suspend.vmstate/suspend.json")
	}
	if s.CTLSuspended {
		out = append(out, "suspended/")
	}
	if s.CTLSuspendedPart {
		out = append(out, "suspended.part/")
	}
	if s.ResumePending {
		out = append(out, ".reims-go-resume.json")
	}
	return out
}

// MutationCheckOptions tunes MutationGuard checks for specific call sites.
type MutationCheckOptions struct {
	// SuspendCode overrides the CodedError code when blocked by legacy suspend
	// state. Defaults to "E_VM_SUSPENDED".
	SuspendCode string
	// AllowLegacyQEMURunning allows legacy QEMU online mutations (such as
	// scheduling guest_lang on a running QEMU VM) while still blocking live
	// FyRun processes and all legacy suspend formats.
	AllowLegacyQEMURunning bool
}

// MutationGuard is the unified pre-mutation guard across FyRun and legacy QEMU
// runtimes so callers (Delete, Set, Clone, Insert, Eject, Resize, Compact,
// UpgradeNVMe) can never delete, mutate, or clone a running or suspended VM.
type MutationGuard struct {
	Locale        i18n.Locale
	FyRun         fyrun.Manager
	inspectFyRun  func(vmDir string) (fyrun.RuntimeState, bool)
	inspectLegacy func(vmDir string) (registry.LegacyState, error)
}

// Inspect checks live FyRun state, live legacy QEMU qemu.pid, and both legacy
// QEMU suspend formats (Go suspend.vmstate/suspend.json + staged .tmp pairs,
// and ctl suspended/ / suspended.part/ + .reims-go-resume.json).
func (g MutationGuard) Inspect(vmDir string) (MutationState, error) {
	if strings.TrimSpace(vmDir) == "" {
		return MutationState{}, errors.New("VM directory is required")
	}

	var out MutationState
	if g.inspectFyRun != nil {
		out.FyRunState, out.FyRunRunning = g.inspectFyRun(vmDir)
	} else {
		out.FyRunState, out.FyRunRunning = g.FyRun.InspectRunning(vmDir)
	}

	legacyFn := g.inspectLegacy
	if legacyFn == nil {
		legacyFn = registry.InspectLegacyState
	}
	legacy, err := legacyFn(vmDir)
	if err != nil && !isMissingVMToml(vmDir, err) {
		return out, err
	}
	out.LegacyState = legacy
	out.LegacyQEMURunning = legacy.ActivePID
	if legacy.ActivePID {
		out.LegacyQEMUPID = legacy.PID
	}
	out.GoSuspended = legacy.GoSuspended
	out.CTLSuspended = legacy.CTLSuspended
	out.CTLSuspendedPart = legacy.CTLSuspendedPart
	out.ResumePending = legacy.ResumePending

	// Also inspect staged Go suspend artifacts (suspend.vmstate.tmp + suspend.json.tmp)
	// and fail closed if suspend files cannot be inspected.
	goPresent, err := reims.InspectSuspendState(vmDir)
	if err != nil {
		return out, err
	}
	if goPresent {
		out.GoSuspended = true
	}
	return out, nil
}

// Check fails closed if vmDir has a live FyRun process, a live legacy QEMU
// process, any legacy QEMU suspend state (Go or ctl format), or indeterminate
// state on disk.
func (g MutationGuard) Check(vmDir, vmName, action string) error {
	return g.CheckWithOptions(vmDir, vmName, action, MutationCheckOptions{})
}

// CheckWithOptions performs the unified running/suspend guard with optional
// error code and legacy QEMU running policy overrides.
func (g MutationGuard) CheckWithOptions(vmDir, vmName, action string, opts MutationCheckOptions) error {
	label := strings.TrimSpace(vmName)
	if label == "" {
		label = filepath.Base(vmDir)
	}
	act := strings.TrimSpace(action)
	if act == "" {
		act = "modifying this VM"
	}

	st, err := g.Inspect(vmDir)
	if err != nil {
		return fmt.Errorf("inspect VM %s before %s: %w", label, act, err)
	}
	if st.FyRunRunning {
		return fmt.Errorf("stop %s (FyRun PID %d) before %s: %w", label, st.FyRunState.PID, act, ErrFyRunRunning)
	}
	if st.LegacyQEMURunning && !opts.AllowLegacyQEMURunning {
		return fmt.Errorf("stop %s (QEMU PID %d) before %s: %w", label, st.LegacyQEMUPID, act, ErrLegacyQEMURunning)
	}
	if st.Suspended() {
		code := strings.TrimSpace(opts.SuspendCode)
		if code == "" {
			code = "E_VM_SUSPENDED"
		}
		cause := fmt.Errorf("%w (%s)", ErrLegacySuspended, strings.Join(st.SuspendFormats(), ", "))
		return i18n.NewCodedError(g.Locale, code, "err.suspend.action_blocked", i18n.Vars{"name": label}, cause)
	}
	return nil
}

// LockAndCheck acquires the VM operation lock for vmDir and runs Check while
// holding it. On error the lock is released before returning.
func (g MutationGuard) LockAndCheck(ctx context.Context, vmDir, vmName, action string) (func(), error) {
	return g.LockAndCheckWithOptions(ctx, vmDir, vmName, action, MutationCheckOptions{})
}

// LockAndCheckWithOptions acquires the VM operation lock for vmDir and runs
// CheckWithOptions while holding it. On error the lock is released before returning.
func (g MutationGuard) LockAndCheckWithOptions(ctx context.Context, vmDir, vmName, action string, opts MutationCheckOptions) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	label := strings.TrimSpace(vmName)
	if label == "" {
		label = filepath.Base(vmDir)
	}
	release, err := reims.LockVMOperation(vmDir)
	if errors.Is(err, reims.ErrVMOperationBusy) {
		return nil, i18n.NewCodedError(g.Locale, "E_SUSPEND_BUSY", "err.suspend.busy", i18n.Vars{"name": label}, nil)
	}
	if err != nil {
		return nil, err
	}
	if err := g.CheckWithOptions(vmDir, label, action, opts); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func isMissingVMToml(vmDir string, err error) bool {
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		return false
	}
	return filepath.Clean(pathErr.Path) == filepath.Clean(filepath.Join(vmDir, "vm.toml"))
}
