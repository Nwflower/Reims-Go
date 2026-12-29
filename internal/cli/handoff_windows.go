//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v2/pkg/options"
	"golang.org/x/sys/windows"
)

// Handing work to the desktop window speaks Wails v2's own single-instance
// protocol (internal/frontend/desktop/windows/single_instance.go, v2.17.1):
// the first instance owns a message-only window named
// "wails-app-<id>-sic" / "wails-app-<id>-siw" and reads a JSON
// options.SecondInstanceData from WM_COPYDATA with dwData 1542. Recheck
// these names when upgrading Wails.
const (
	wmCopyData         = 0x004A
	wailsCopyDataID    = 1542
	smtoAbortIfHung    = 0x0002
	hwndMessage        = ^uintptr(2) // HWND_MESSAGE, (HWND)-3
	detachedProcess    = 0x00000008
	windowHandoffWorks = true
)

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procFindWindowExW       = user32.NewProc("FindWindowExW")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
	procGetWindowPID        = user32.NewProc("GetWindowThreadProcessId")
	procAllowSetForeground  = user32.NewProc("AllowSetForegroundWindow")
)

type copyDataStruct struct {
	dwData uintptr
	cbData uint32
	lpData uintptr
}

// findWindow returns the running Reims-Go window's message window, or 0.
func findWindow() uintptr {
	id := "wails-app-" + InstanceID
	class, err := syscall.UTF16PtrFromString(id + "-sic")
	if err != nil {
		return 0
	}
	name, err := syscall.UTF16PtrFromString(id + "-siw")
	if err != nil {
		return 0
	}
	h, _, _ := procFindWindowExW.Call(hwndMessage, 0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)))
	return h
}

// WindowForUpdate identifies the client with Wails' single-instance window.
// A missing window may mean the older client has just acquired its lock.
func WindowForUpdate() uint32 {
	hwnd := findWindow()
	if hwnd == 0 {
		lockName := "wails-app-" + InstanceID + "sim"
		h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, windows.StringToUTF16Ptr(lockName))
		if err == nil {
			defer windows.CloseHandle(h)
			for i := 0; i < 20 && hwnd == 0; i++ {
				time.Sleep(25 * time.Millisecond)
				hwnd = findWindow()
			}
		}
	}
	return windowPID(hwnd)
}

func windowPID(hwnd uintptr) uint32 {
	var pid uint32
	if hwnd != 0 {
		procGetWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	}
	return pid
}

func allowForeground(pid uint32) {
	if pid != 0 {
		procAllowSetForeground.Call(uintptr(pid))
	}
}

func legacyHandoff(args []string, timeoutMS uint32) (bool, error) {
	hwnd := findWindow()
	if hwnd == 0 {
		return false, nil
	}
	allowForeground(windowPID(hwnd))
	return true, sendLegacy(hwnd, args, timeoutMS)
}

func sendToWindow(hwnd uintptr, args []string, timeoutMS uint32) error {
	_, err := forwardSecond(context.Background(), args, func() (bool, error) {
		if hwnd == 0 || findWindow() != hwnd {
			return false, errors.New("desktop exited during handoff")
		}
		return true, sendLegacy(hwnd, args, timeoutMS)
	})
	return err
}

func sendLegacy(hwnd uintptr, args []string, timeoutMS uint32) error {
	wd, _ := os.Getwd()
	payload, err := json.Marshal(options.SecondInstanceData{Args: args, WorkingDirectory: wd})
	if err != nil {
		return err
	}
	buf, err := syscall.UTF16FromString(string(payload)) // NUL-terminated
	if err != nil {
		return err
	}
	cds := copyDataStruct{
		dwData: wailsCopyDataID,
		cbData: uint32(len(buf) * 2),
		lpData: uintptr(unsafe.Pointer(&buf[0])),
	}
	if timeoutMS != 0 {
		var result uintptr
		sent, _, _ := procSendMessageTimeoutW.Call(hwnd, wmCopyData, 0,
			uintptr(unsafe.Pointer(&cds)), smtoAbortIfHung, uintptr(timeoutMS), uintptr(unsafe.Pointer(&result)))
		runtime.KeepAlive(buf)
		if sent == 0 {
			return errors.New("desktop window did not respond")
		}
		return nil
	}
	procSendMessageW.Call(hwnd, wmCopyData, 0, uintptr(unsafe.Pointer(&cds)))
	runtime.KeepAlive(buf)
	return nil
}

// spawnWindow launches this executable as the desktop window, detached from
// the caller's console and Ctrl+C, with no handles of the caller's: a pipe an
// agent reads from must close when this command exits, not when Reims-Go does.
func spawnWindow(args []string) error {
	// A windowless Core is invisible to the legacy findWindow probe.
	if sent, err := ForwardSecondInstance(context.Background(), args); err != nil || sent {
		return err
	}
	return spawnWindowWithDataRoot(args, "")
}

func spawnWindowWithDataRoot(args []string, dataRoot string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if dataRoot != "" {
		args = append(args, WindowArgs{DataRoot: dataRoot}.Args()...)
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process == nil {
		return errors.New("reims-go window did not start")
	}
	return cmd.Process.Release()
}

func spawnDetachedCLI(args []string) error {
	return spawnWindowWithDataRoot(args, "")
}
