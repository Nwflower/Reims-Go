package app

import (
	"context"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/usb"
)

// USBDeviceView is one host USB device as the window lists it.
type USBDeviceView = usb.DeviceView

// USBStateView is the USB page's whole state for one VM.
type USBStateView = usb.StateView

// usbTarget resolves a VM and its folder.
func (a *App) usbTarget(ctx context.Context, driverID, name string) (driver.VMInfo, error) {
	if a.driverRouter == nil {
		return driver.VMInfo{}, fmt.Errorf("usb: no driver is loaded")
	}
	_, info, err := a.driverRouter.ResolveRef(ctx, driver.VMRef{DriverID: driverID, Name: name})
	if err != nil {
		return driver.VMInfo{}, err
	}
	if info.Directory == "" {
		return driver.VMInfo{}, fmt.Errorf("usb: %s has no folder", name)
	}
	return info, nil
}

// usbQMPPath is the VM's QMP socket, as the window's other features find it.
func (a *App) usbQMPPath(info driver.VMInfo) string {
	a.mu.Lock()
	tmp := ""
	if a.cfg != nil {
		tmp = a.cfg.TempDir()
	}
	a.mu.Unlock()
	return qmp.SocketPathForVM(info.Directory, info.Name, tmp)
}

// ListUSBDevices returns the host's USB devices and what this VM has of them.
func (a *App) ListUSBDevices(driverID, name string) (USBStateView, error) {
	ctx, cancel := context.WithTimeout(a.baseCtx(), 15*time.Second)
	defer cancel()
	info, err := a.usbTarget(ctx, driverID, name)
	if err != nil {
		return USBStateView{}, err
	}
	return usb.Inspect(ctx, info.Directory, a.usbQMPPath(info), info.State == "running"), nil
}

// AttachUSBDevice gives one host USB device to the running VM, as itself or as a
// disk. The session it starts does the work and reports through its state file.
func (a *App) AttachUSBDevice(driverID, name, instanceID, mode string, readOnly bool) error {
	ctx, cancel := context.WithTimeout(a.baseCtx(), 20*time.Second)
	defer cancel()
	info, err := a.usbTarget(ctx, driverID, name)
	if err != nil {
		return err
	}
	if info.State != "running" {
		return fmt.Errorf("usb: %s is not running", name)
	}
	opts, err := usb.Prepare(ctx, usb.AttachOptions{
		VMDir:    info.Directory,
		VMPaths:  []string{info.DiskPath},
		QMPPath:  a.usbQMPPath(info),
		Device:   instanceID,
		Mode:     mode,
		ReadOnly: readOnly,
	})
	if err != nil {
		return err
	}
	label := instanceID
	if device, ok := usb.Find(instanceID); ok {
		label = device.Name
	}
	a.emitLog("usb", fmt.Sprintf("Giving %s to %s on port %d...", label, name, opts.Port))
	if err := usb.Spawn(usb.SessionKind(opts.Mode), opts); err != nil {
		// The port was reserved for this session; it never started, so give the
		// reservation back instead of leaving the port out of use for a while.
		usb.ReleaseClaim(opts.VMDir, opts.Port)
		return err
	}
	a.emitStateChanged()
	return nil
}

// DetachUSBDevice asks the session that has a device to give it back.
func (a *App) DetachUSBDevice(driverID, name, instanceID string) error {
	ctx, cancel := context.WithTimeout(a.baseCtx(), 10*time.Second)
	defer cancel()
	info, err := a.usbTarget(ctx, driverID, name)
	if err != nil {
		return err
	}
	if err := usb.Stop(info.Directory, instanceID); err != nil {
		return err
	}
	a.emitLog("usb", fmt.Sprintf("Giving the device of %s back to Windows...", name))
	a.emitStateChanged()
	return nil
}

// RepairUSBDevices puts back what a session that was ended by force left behind:
// a driver filter, a disabled function, a disk taken offline. It needs the
// administrator's confirmation.
func (a *App) RepairUSBDevices() error {
	ctx, cancel := context.WithTimeout(a.baseCtx(), 2*time.Minute)
	defer cancel()
	a.emitLog("usb", "Repairing what earlier USB sessions left...")
	if err := usb.RepairElevated(ctx); err != nil {
		a.emitLog("usb", "USB repair failed: "+err.Error())
		return err
	}
	a.emitLog("usb", "USB repair finished.")
	a.emitStateChanged()
	return nil
}
