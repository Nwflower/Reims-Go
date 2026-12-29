//go:build windows

package prociso

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SpawnInRuntimeJobNullIO assigns the suspended child and records its raw
// FILETIME before allowing the first instruction to execute.
func SpawnInRuntimeJobNullIO(job *RuntimeJob, exe string, args []string, workDir string, onSpawned func(uint32, int64) error) (*NullIOManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	pi, err := createSuspendedNullIO(exe, args, workDir)
	if err != nil {
		return nil, fmt.Errorf("create null-stdio process %s: %w", exe, err)
	}
	if err := job.AssignHandle(pi.Process); err != nil {
		abortSuspendedProcess(pi)
		return nil, err
	}
	var ct, et, kt, ut windows.Filetime
	if err := windows.GetProcessTimes(pi.Process, &ct, &et, &kt, &ut); err != nil {
		abortSuspendedProcess(pi)
		return nil, fmt.Errorf("GetProcessTimes(%d): %w", pi.ProcessId, err)
	}
	created := int64(ct.HighDateTime)<<32 | int64(ct.LowDateTime)
	if onSpawned != nil {
		if err := onSpawned(pi.ProcessId, created); err != nil {
			abortSuspendedAndWait(pi, windows.INFINITE)
			return nil, err
		}
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		abortSuspendedProcess(pi)
		return nil, fmt.Errorf("ResumeThread(%d): %w", pi.ProcessId, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return &NullIOManagedProcess{child: StdioManagedProcess{
		stdioCommon: stdioCommon{pid: int(pi.ProcessId), createTime100ns: created},
		handle:      pi.Process,
		handleAlive: true,
	}}, nil
}

func createSuspendedNullIO(exe string, args []string, workDir string) (windows.ProcessInformation, error) {
	var pi windows.ProcessInformation
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return pi, err
	}
	line, err := windows.UTF16PtrFromString(buildCommandLine(exe, args))
	if err != nil {
		return pi, err
	}
	var dir *uint16
	if strings.TrimSpace(workDir) != "" {
		dir, err = windows.UTF16PtrFromString(workDir)
		if err != nil {
			return pi, err
		}
	}
	// Restrict inheritance to NUL, even when another launcher has inheritable
	// pipe ends open concurrently. Release our copy before job assignment.
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return pi, err
	}
	defer attrs.Delete()
	sa := windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(sa))
	nul, err := windows.CreateFile(windows.StringToUTF16Ptr(os.DevNull), windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &sa, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return pi, fmt.Errorf("open NUL: %w", err)
	}
	defer windows.CloseHandle(nul)
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&nul), unsafe.Sizeof(nul)); err != nil {
		return pi, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = nul, nul, nul
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | createNewProcessGroup | createNoWindow)
	err = windows.CreateProcess(app, line, nil, nil, true, flags, nil, dir, &si.StartupInfo, &pi)
	return pi, err
}
