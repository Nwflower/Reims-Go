package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/xembed"
)

// VMEmbedSupported reports whether the app can host a running VM's own window
// inside the app window (Linux X11/XWayland sessions). When false the UI keeps
// the frame-stream preview.
func (a *App) VMEmbedSupported() bool {
	return xembed.Available()
}

// EmbedVMWindow reparents the running VM's vGPU window into the app window at
// the given rectangle, in app-window pixels (CSS pixels × devicePixelRatio).
// The VM must have been started with SDL_VIDEO_DRIVER=x11 so its window is an
// X11 window the app can adopt.
func (a *App) EmbedVMWindow(driverID, name string, x, y, w, h int) error {
	if !xembed.Available() {
		return errors.New("窗口嵌入仅支持 X11 会话")
	}
	pid, err := a.vmQEMUPID(name)
	if err != nil {
		return err
	}
	appXID, err := xembed.FindAppWindow()
	if err != nil {
		return err
	}
	vmXID, err := xembed.FindVMWindow(pid)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[xembed] embed vm=%s pid=%d app=0x%x vm=0x%x rect=%d,%d %dx%d\n", name, pid, appXID, vmXID, x, y, w, h)
	return xembed.Embed(vmXID, appXID, x, y, w, h)
}

// MoveVMWindow repositions/resizes the embedded VM window to follow the page
// layout (scroll, window resize, zoom toggle).
func (a *App) MoveVMWindow(x, y, w, h int) error {
	fmt.Fprintf(os.Stderr, "[xembed] move rect=%d,%d %dx%d\n", x, y, w, h)
	return xembed.Move(x, y, w, h)
}

// DetachVMWindow hands the embedded VM window back to the window manager as a
// normal toplevel window. Called when the page leaves the VM or the VM stops.
func (a *App) DetachVMWindow() error {
	fmt.Fprintf(os.Stderr, "[xembed] detach\n")
	return xembed.Detach()
}

// vmQEMUPID reads the VM's qemu.pid and checks the process is alive.
func (a *App) vmQEMUPID(name string) (int, error) {
	dir := a.vmDirectoryForName(name)
	if dir == "" {
		return 0, fmt.Errorf("找不到虚拟机 %s 的目录", name)
	}
	data, err := os.ReadFile(filepath.Join(dir, "qemu.pid"))
	if err != nil {
		return 0, fmt.Errorf("虚拟机 %s 未在运行", name)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil || pid <= 0 {
		return 0, fmt.Errorf("虚拟机 %s 的进程号无效", name)
	}
	if !vmDirRunning(dir) {
		return 0, fmt.Errorf("虚拟机 %s 未在运行", name)
	}
	return pid, nil
}
