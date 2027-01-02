//go:build windows

package prociso

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// StdioManagedProcess wraps a suspended-created, RuntimeJob-assigned child
// process with stdio pipes and an original OS process handle (zero PID reuse,
// zero unguarded escape window before job assignment per v1.5 §4.2 #2).
type StdioManagedProcess struct {
	stdioCommon
	handle windows.Handle

	waitOnce sync.Once
	exitCode int
	waitErr  error

	closeMu     sync.Mutex
	handleAlive bool
}

func makeInheritablePipe(childGetsReadEnd bool) (parent *os.File, child windows.Handle, err error) {
	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, 0); err != nil {
		return nil, 0, fmt.Errorf("CreatePipe: %w", err)
	}
	if childGetsReadEnd {
		if err := windows.SetHandleInformation(r, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			_ = windows.CloseHandle(r)
			_ = windows.CloseHandle(w)
			return nil, 0, fmt.Errorf("SetHandleInformation(stdin): %w", err)
		}
		return os.NewFile(uintptr(w), "child-stdin"), r, nil
	}
	if err := windows.SetHandleInformation(w, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = windows.CloseHandle(r)
		_ = windows.CloseHandle(w)
		return nil, 0, fmt.Errorf("SetHandleInformation(stdio): %w", err)
	}
	return os.NewFile(uintptr(r), "child-stdio"), w, nil
}

// SpawnInRuntimeJobWithStdio launches exe with CREATE_SUSPENDED and inherited
// stdio pipes, assigns the original process handle to job and records its
// creation time BEFORE resuming the primary thread.
func SpawnInRuntimeJobWithStdio(job *RuntimeJob, exe string, args []string, workDir string, onSpawned func(uint32, int64) error) (*StdioManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	stdinParent, stdinChild, err := makeInheritablePipe(true)
	if err != nil {
		return nil, err
	}
	stdoutParent, stdoutChild, err := makeInheritablePipe(false)
	if err != nil {
		_ = stdinParent.Close()
		_ = windows.CloseHandle(stdinChild)
		return nil, err
	}
	stderrParent, stderrChild, err := makeInheritablePipe(false)
	if err != nil {
		_ = stdinParent.Close()
		_ = stdoutParent.Close()
		_ = windows.CloseHandle(stdinChild)
		_ = windows.CloseHandle(stdoutChild)
		return nil, err
	}
	closeChildEnds := func() {
		_ = windows.CloseHandle(stdinChild)
		_ = windows.CloseHandle(stdoutChild)
		_ = windows.CloseHandle(stderrChild)
	}
	closeParentEnds := func() {
		_ = stdinParent.Close()
		_ = stdoutParent.Close()
		_ = stderrParent.Close()
	}

	exePtr, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		closeChildEnds()
		closeParentEnds()
		return nil, err
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(buildCommandLine(exe, args))
	if err != nil {
		closeChildEnds()
		closeParentEnds()
		return nil, err
	}
	var dirPtr *uint16
	if strings.TrimSpace(workDir) != "" {
		dirPtr, err = syscall.UTF16PtrFromString(workDir)
		if err != nil {
			closeChildEnds()
			closeParentEnds()
			return nil, err
		}
	}

	// Another launcher may have inheritable handles open concurrently.
	// Limit this child to its own stdin and output pipes.
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		closeChildEnds()
		closeParentEnds()
		return nil, err
	}
	defer attrs.Delete()
	handles := [...]windows.Handle{stdinChild, stdoutChild, stderrChild}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		closeChildEnds()
		closeParentEnds()
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = stdinChild
	si.StdOutput = stdoutChild
	si.StdErr = stderrChild

	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | createNewProcessGroup | createNoWindow)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(exePtr, cmdLinePtr, nil, nil, true, flags, nil, dirPtr, &si.StartupInfo, &pi); err != nil {
		closeChildEnds()
		closeParentEnds()
		return nil, fmt.Errorf("CreateProcess(%s): %w", exe, err)
	}
	// Parent no longer needs child pipe ends once CreateProcess returns.
	closeChildEnds()

	// Assign to KILL_ON_JOB_CLOSE RuntimeJob BEFORE resuming primary thread!
	if err := job.AssignHandle(pi.Process); err != nil {
		abortSuspendedProcess(pi)
		closeParentEnds()
		return nil, err
	}

	var ct, et, kt, ut windows.Filetime
	var ct100ns int64
	if err := windows.GetProcessTimes(pi.Process, &ct, &et, &kt, &ut); err == nil {
		// Match journal.ProcessCreateTime100ns exact raw Windows FILETIME encoding.
		ct100ns = (int64(ct.HighDateTime) << 32) | int64(ct.LowDateTime)
	}

	if onSpawned != nil {
		if err := onSpawned(pi.ProcessId, ct100ns); err != nil {
			abortSuspendedAndWait(pi, windows.INFINITE)
			closeParentEnds()
			return nil, err
		}
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		abortSuspendedProcess(pi)
		closeParentEnds()
		return nil, fmt.Errorf("ResumeThread(%d): %w", pi.ProcessId, err)
	}
	_ = windows.CloseHandle(pi.Thread)

	return &StdioManagedProcess{
		stdioCommon: stdioCommon{
			pid:             int(pi.ProcessId),
			createTime100ns: ct100ns,
			stdin:           stdinParent,
			stdout:          stdoutParent,
			stderr:          stderrParent,
		},
		handle:      pi.Process,
		handleAlive: true,
	}, nil
}

// Wait blocks on the original OS process handle at most once, caching the exit
// code and closing the OS handle cleanly after termination.
func (p *StdioManagedProcess) Wait() (int, error) {
	p.waitOnce.Do(func() {
		ev, err := windows.WaitForSingleObject(p.handle, windows.INFINITE)
		if err != nil {
			p.exitCode = -1
			p.waitErr = err
		} else if ev != windows.WAIT_OBJECT_0 {
			p.exitCode = -1
			p.waitErr = fmt.Errorf("WaitForSingleObject returned 0x%x", ev)
		} else {
			var code uint32
			if gErr := windows.GetExitCodeProcess(p.handle, &code); gErr != nil {
				p.exitCode = -1
				p.waitErr = gErr
			} else {
				p.exitCode = int(code)
			}
		}
		p.closeMu.Lock()
		if p.handleAlive && p.handle != 0 {
			_ = windows.CloseHandle(p.handle)
			p.handle = 0
			p.handleAlive = false
		}
		p.closeMu.Unlock()
	})
	return p.exitCode, p.waitErr
}

// Kill forcibly terminates the child via its original OS process handle while
// holding closeMu so Wait() cannot close the handle concurrently (P0-2).
func (p *StdioManagedProcess) Kill() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if !p.handleAlive || p.handle == 0 {
		return nil
	}
	return windows.TerminateProcess(p.handle, 1)
}
