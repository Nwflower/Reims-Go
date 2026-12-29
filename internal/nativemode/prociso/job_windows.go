//go:build windows

// Package prociso implements Windows RuntimeJob isolation (explicit
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE), independent survival breakaway probes,
// OS-handle process waits, and same-user SDDL-protected IPC pipes per
// docs/specs/native-mode-windows-v1.md §4.2 & §4.4.
package prociso

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	// ErrBreakawayDenied indicates the current process sits inside an outer Job
	// with KILL_ON_JOB_CLOSE that forbids breakaway, so Broker/Watchdog cannot
	// prove independent survival (Preflight fail-closed per §4.2).
	ErrBreakawayDenied = errors.New("outer Windows job forbids breakaway; cannot guarantee independent Watchdog/Broker survival")
)

const (
	createBreakawayFromJob = 0x01000000
	createNoWindow         = 0x08000000
	createNewProcessGroup  = 0x00000200
)

var (
	user32ProcIso      = syscall.NewLazyDLL("user32.dll")
	procFindWindowW    = user32ProcIso.NewProc("FindWindowW")
	kernel32ProcIso    = windows.NewLazySystemDLL("kernel32.dll")
	procIsProcessInJob = kernel32ProcIso.NewProc("IsProcessInJob")
)

// RuntimeJob owns a Windows Job Object explicitly configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE (non-inheritable). Closing the job or
// terminating the owning Agent deterministically terminates all managed VMM
// children with zero orphans.
type RuntimeJob struct {
	mu     sync.Mutex
	handle windows.Handle
}

// NewRuntimeJob creates a non-inheritable Job Object and immediately enforces
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE. If setting the limit fails, the handle is
// closed immediately and an error is returned.
func NewRuntimeJob() (*RuntimeJob, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}
	return &RuntimeJob{handle: h}, nil
}

// AssignHandle attaches an existing OS process handle to j.
func (j *RuntimeJob) AssignHandle(procHandle windows.Handle) error {
	if j == nil {
		return errors.New("RuntimeJob is nil")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return errors.New("RuntimeJob is closed")
	}
	if err := windows.AssignProcessToJobObject(j.handle, procHandle); err != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return nil
}

// Close explicitly terminates all processes in the job and closes its handle.
func (j *RuntimeJob) Close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.handle = 0
	j.mu.Unlock()
	if h == 0 {
		return
	}
	_ = windows.TerminateJobObject(h, 1)
	_ = windows.CloseHandle(h)
}

// ManagedProcess holds the original OS process handle so Wait/Terminate never
// suffer from PID reuse.
type ManagedProcess struct {
	PID    uint32
	handle windows.Handle
	once   sync.Once
}

// Wait blocks until the process exits or timeout elapses.
func (p *ManagedProcess) Wait(timeout time.Duration) (bool, error) {
	if p == nil || p.handle == 0 {
		return true, nil
	}
	ms := uint32(windows.INFINITE)
	if timeout >= 0 {
		ms = uint32(timeout.Milliseconds())
	}
	ev, err := windows.WaitForSingleObject(p.handle, ms)
	if err != nil {
		return false, err
	}
	switch ev {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, fmt.Errorf("WaitForSingleObject returned 0x%x", ev)
	}
}

// TerminateAndWait forcibly terminates the process by its original handle and
// waits up to timeout for kernel exit confirmation.
func (p *ManagedProcess) TerminateAndWait(timeout time.Duration) error {
	if p == nil || p.handle == 0 {
		return nil
	}
	_ = windows.TerminateProcess(p.handle, 1)
	exited, err := p.Wait(timeout)
	if err != nil {
		return err
	}
	if !exited {
		return fmt.Errorf("process pid=%d did not exit within %s after TerminateProcess", p.PID, timeout)
	}
	return nil
}

// Close releases the OS process handle.
func (p *ManagedProcess) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		if p.handle != 0 {
			_ = windows.CloseHandle(p.handle)
			p.handle = 0
		}
	})
}

func quoteWinArg(s string) string {
	return windows.EscapeArg(s)
}

func buildCommandLine(exe string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteWinArg(exe))
	for _, a := range args {
		parts = append(parts, quoteWinArg(a))
	}
	return strings.Join(parts, " ")
}

func createProcessWithFlags(exe string, args []string, workDir string, flags uint32) (windows.ProcessInformation, error) {
	exePtr, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(buildCommandLine(exe, args))
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	var dirPtr *uint16
	if strings.TrimSpace(workDir) != "" {
		dirPtr, err = syscall.UTF16PtrFromString(workDir)
		if err != nil {
			return windows.ProcessInformation{}, err
		}
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(exePtr, cmdLinePtr, nil, nil, false, flags, nil, dirPtr, &si, &pi); err != nil {
		return windows.ProcessInformation{}, err
	}
	return pi, nil
}

func abortSuspendedProcess(pi windows.ProcessInformation) {
	abortSuspendedAndWait(pi, 2000)
}

func abortSuspendedAndWait(pi windows.ProcessInformation, timeout uint32) {
	_ = windows.TerminateProcess(pi.Process, 1)
	_, _ = windows.WaitForSingleObject(pi.Process, timeout)
	_ = windows.CloseHandle(pi.Thread)
	_ = windows.CloseHandle(pi.Process)
}

func resumeSuspendedProcess(pi windows.ProcessInformation, label string) (*ManagedProcess, error) {
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		abortSuspendedProcess(pi)
		return nil, fmt.Errorf("%s(%d): %w", label, pi.ProcessId, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return &ManagedProcess{PID: pi.ProcessId, handle: pi.Process}, nil
}

// SpawnInRuntimeJob launches exe with CREATE_SUSPENDED, assigns it to job BEFORE
// resuming its primary thread, and terminates the suspended child immediately
// if job assignment fails (zero unguarded process escape per §4.2 #2).
func SpawnInRuntimeJob(job *RuntimeJob, exe string, args []string, workDir string, hideWindow bool) (*ManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	flags := uint32(windows.CREATE_SUSPENDED | createNewProcessGroup)
	if hideWindow {
		flags |= createNoWindow
	}
	pi, err := createProcessWithFlags(exe, args, workDir, flags)
	if err != nil {
		return nil, fmt.Errorf("CreateProcess(%s): %w", exe, err)
	}
	if err := job.AssignHandle(pi.Process); err != nil {
		abortSuspendedProcess(pi)
		return nil, err
	}
	return resumeSuspendedProcess(pi, "ResumeThread")
}

// IsProcessHandleInJob reports whether procHandle belongs to any Windows Job Object.
func IsProcessHandleInJob(procHandle windows.Handle) (bool, error) {
	if err := procIsProcessInJob.Find(); err != nil {
		return false, err
	}
	var inJob int32
	r, _, callErr := procIsProcessInJob.Call(uintptr(procHandle), 0, uintptr(unsafe.Pointer(&inJob)))
	if r == 0 {
		return false, fmt.Errorf("IsProcessInJob: %w", callErr)
	}
	return inJob != 0, nil
}

// IsCurrentProcessInJob reports whether the current process is assigned to any
// Windows Job Object.
func IsCurrentProcessInJob() (bool, error) {
	return IsProcessHandleInJob(windows.CurrentProcess())
}

// SpawnDetachedIndependent launches Watchdog or RM Broker outside any outer
// Windows Job Object using CREATE_BREAKAWAY_FROM_JOB when the caller is inside
// a Job, and verifies on the spawned process handle that it truly escaped the
// outer Job before resuming. Fails closed with ErrBreakawayDenied otherwise.
func SpawnDetachedIndependent(exe string, args []string, workDir string) (*ManagedProcess, error) {
	inJob, err := IsCurrentProcessInJob()
	if err != nil {
		return nil, fmt.Errorf("probe outer job state: %w", err)
	}
	flags := uint32(windows.CREATE_SUSPENDED | createNoWindow | createNewProcessGroup)
	if inJob {
		flags |= createBreakawayFromJob
	}
	pi, err := createProcessWithFlags(exe, args, workDir, flags)
	if err != nil {
		if inJob && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, fmt.Errorf("%w: %v", ErrBreakawayDenied, err)
		}
		return nil, fmt.Errorf("CreateProcess detached(%s): %w", exe, err)
	}
	if inJob {
		childInJob, jErr := IsProcessHandleInJob(pi.Process)
		if jErr != nil || childInJob {
			abortSuspendedProcess(pi)
			if jErr != nil {
				return nil, fmt.Errorf("%w: verify child job escape: %v", ErrBreakawayDenied, jErr)
			}
			return nil, fmt.Errorf("%w: child process remained inside outer job", ErrBreakawayDenied)
		}
	}
	return resumeSuspendedProcess(pi, "ResumeThread detached")
}

// TerminateProcessByIdentity opens pid, verifies its exact GetProcessTimes
// creation timestamp before terminating (preventing PID-reuse kills), terminates
// it, and waits on that same OS handle until kernel exit confirmation.
func TerminateProcessByIdentity(pid uint32, expectedCreateTime100ns int64, timeout time.Duration) error {
	if pid == 0 || expectedCreateTime100ns <= 0 {
		return fmt.Errorf("invalid target process identity pid=%d create_time=%d", pid, expectedCreateTime100ns)
	}
	access := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_TERMINATE | windows.SYNCHRONIZE)
	h, err := windows.OpenProcess(access, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
			return nil
		}
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(h)

	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return fmt.Errorf("GetProcessTimes(%d): %w", pid, err)
	}
	actualCT := int64(uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime))
	if actualCT != expectedCreateTime100ns {
		// Original process already exited and PID was reused; do NOT kill the new process.
		return nil
	}
	_ = windows.TerminateProcess(h, 1)
	ms := uint32(windows.INFINITE)
	if timeout > 0 {
		ms = uint32(timeout.Milliseconds())
	}
	ev, err := windows.WaitForSingleObject(h, ms)
	if err != nil {
		return fmt.Errorf("WaitForSingleObject(%d): %w", pid, err)
	}
	if ev != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("process pid=%d did not exit within %s", pid, timeout)
	}
	return nil
}

// HasExplorerShell reports whether the Windows Explorer taskbar shell window
// ("Shell_TrayWnd") is currently present.
func HasExplorerShell() bool {
	cls, err := syscall.UTF16PtrFromString("Shell_TrayWnd")
	if err != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	return hwnd != 0
}

// EnsureExplorerShellIfExpected launches %WINDIR%\explorer.exe ONLY when
// shellWasExplorer is true AND Shell_TrayWnd is missing (never disrupting
// custom third-party shells per §4.4).
func EnsureExplorerShellIfExpected(shellWasExplorer bool) error {
	if !shellWasExplorer || HasExplorerShell() {
		return nil
	}
	winDir := strings.TrimSpace(os.Getenv("WINDIR"))
	if winDir == "" {
		winDir = `C:\Windows`
	}
	explorerPath := filepath.Join(winDir, "explorer.exe")
	exePtr, err := syscall.UTF16PtrFromString(explorerPath)
	if err != nil {
		return err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	flags := uint32(createNewProcessGroup | windows.NORMAL_PRIORITY_CLASS)
	if err := windows.CreateProcess(exePtr, nil, nil, nil, false, flags, nil, nil, &si, &pi); err != nil {
		return fmt.Errorf("relaunch explorer.exe: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	_ = windows.CloseHandle(pi.Process)
	return nil
}
