//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrElevationDeclined is the Windows UAC prompt answered with no.
var ErrElevationDeclined = errors.New("usb: the administrator's confirmation was declined")

var (
	modShell32          = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")
)

const (
	seeMaskNoCloseProcess = 0x00000040
	swHide                = 0
)

// shellExecuteInfo mirrors SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         windows.Handle
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     windows.Handle
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    windows.Handle
	dwHotKey     uint32
	hIcon        windows.Handle
	hProcess     windows.Handle
}

// elevatedProcess is a process started through the UAC prompt.
type elevatedProcess struct {
	handle windows.Handle
}

// exited reports whether the process has ended, and its exit code.
func (p *elevatedProcess) exited() (bool, uint32) {
	if p == nil || p.handle == 0 {
		return true, 0
	}
	event, err := windows.WaitForSingleObject(p.handle, 0)
	if err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		return true, p.exitCode()
	}
	return false, 0
}

func (p *elevatedProcess) exitCode() uint32 {
	if p == nil || p.handle == 0 {
		return 0
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.handle, &code); err != nil {
		return 1
	}
	return code
}

func (p *elevatedProcess) close() {
	if p != nil && p.handle != 0 {
		windows.CloseHandle(p.handle)
		p.handle = 0
	}
}

// runElevatedHidden starts this program again with an administrator's rights,
// without a window, and hands back the process so that its end can be waited
// for. The person's answer to the UAC prompt is the whole of the permission.
func runElevatedHidden(exe string, args []string) (*elevatedProcess, error) {
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return nil, err
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	params, err := syscall.UTF16PtrFromString(quoteArgs(args))
	if err != nil {
		return nil, err
	}
	info := shellExecuteInfo{
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verb,
		lpFile:       file,
		lpParameters: params,
		nShow:        swHide,
	}
	info.cbSize = uint32(unsafe.Sizeof(info))
	r, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) || errors.Is(callErr, windows.ERROR_ACCESS_DENIED) {
			return nil, ErrElevationDeclined
		}
		return nil, fmt.Errorf("usb: starting the elevated helper: %w", callErr)
	}
	return &elevatedProcess{handle: info.hProcess}, nil
}

// quoteArgs renders a Windows command line for the elevated process.
func quoteArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"") {
			quoted = append(quoted, `"`+strings.ReplaceAll(a, `"`, `\"`)+`"`)
			continue
		}
		quoted = append(quoted, a)
	}
	return strings.Join(quoted, " ")
}

// selfExe is this program, which is also its own helper and session.
func selfExe() string {
	exe, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	return exe
}
