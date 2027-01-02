//go:build windows

package sidecarproc

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const procThreadAttributeSecurityCapabilities = 0x00020009

type securityCapabilities struct {
	appContainerSID *windows.SID
	capabilities    *windows.SIDAndAttributes
	count, reserved uint32
}

var (
	userenv       = windows.NewLazySystemDLL("userenv.dll")
	createProfile = userenv.NewProc("CreateAppContainerProfile")
	deleteProfile = userenv.NewProc("DeleteAppContainerProfile")
)

// Each launch owns a fresh profile. Never reuse or remove another process's profile.
func containerSID(id string) (*windows.SID, func(), error) {
	if err := createProfile.Find(); err != nil {
		return nil, nil, err
	}
	if err := deleteProfile.Find(); err != nil {
		return nil, nil, err
	}
	name, err := windows.UTF16PtrFromString(fmt.Sprintf("reims.%.8x.%s", sha256.Sum256([]byte(id)), rand.Text()))
	if err != nil {
		return nil, nil, err
	}
	var sid *windows.SID
	hr, _, _ := createProfile.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if hr != 0 || sid == nil {
		return nil, nil, fmt.Errorf("create AppContainer profile: HRESULT %#x", hr)
	}
	return sid, func() { deleteProfile.Call(uintptr(unsafe.Pointer(name))) }, nil
}

// Stage just the executable in a new directory with a private read/execute
// grant. Never change ACLs on the original package or the user's data tree.
func stageExecutable(dir, src string, sid *windows.SID) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FRFX;;;" + sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, "sidecar.exe"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// StartAppContainer launches a standalone stdio worker with zero capabilities.
// The temporary profile is deleted after the worker exits.
func StartAppContainer(cmd *exec.Cmd, files [3]*os.File, job *SidecarJob, id string) (func(), error) {
	if cmd.Dir == "" || id == "" {
		return nil, fmt.Errorf("AppContainer requires a private data directory and plugin ID")
	}
	sid, removeProfile, err := containerSID(id)
	if err != nil {
		return nil, err
	}
	defer windows.FreeSid(sid)
	dir, err := os.MkdirTemp(cmd.Dir, "sandbox-*")
	if err != nil {
		removeProfile()
		return nil, err
	}
	cleanup := func() { removeProfile(); _ = os.RemoveAll(dir) }
	if err := stageExecutable(dir, cmd.Path, sid); err != nil {
		cleanup()
		return nil, fmt.Errorf("stage AppContainer executable: %w", err)
	}
	proc, err := createIsolatedProcess(dir, cmd.Args[1:], files, job, sid)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("launch AppContainer: %w", err)
	}
	cmd.Process = proc
	return cleanup, nil
}

func createIsolatedProcess(dir string, args []string, files [3]*os.File, job *SidecarJob, sid *windows.SID) (*os.Process, error) {
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	caps := securityCapabilities{appContainerSID: sid}
	if err := attrs.Update(procThreadAttributeSecurityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		return nil, err
	}
	var handles [3]windows.Handle
	self := windows.CurrentProcess()
	for i, f := range files {
		if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, err
		}
		defer windows.CloseHandle(handles[i])
	}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[2]
	exe := filepath.Join(dir, "sidecar.exe")
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return nil, err
	}
	cwd, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return nil, err
	}
	var env []uint16
	for _, key := range []string{"APPDATA", "LOCALAPPDATA", "SystemRoot", "TEMP", "TMP", "USERPROFILE", "windir"} {
		value := os.Getenv(key)
		if strings.EqualFold(key, "SystemRoot") {
			value = root
		}
		pair, err := windows.UTF16FromString(key + "=" + value)
		if err != nil {
			return nil, err
		}
		env = append(env, pair...)
	}
	env = append(env, 0)
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | createNoWindow)
	if err := windows.CreateProcess(app, line, nil, nil, true, flags, &env[0], cwd, &si.StartupInfo, &pi); err != nil {
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	if err := windows.AssignProcessToJobObject(job.handle, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return nil, err
	}
	proc, err := os.FindProcess(int(pi.ProcessId))
	if err != nil {
		job.Close()
		return nil, err
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		job.Close()
		_ = proc.Release()
		return nil, err
	}
	return proc, nil
}
