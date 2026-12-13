// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

// AttachOptions is what a caller knows when it asks for a device to be given.
type AttachOptions struct {
	// VMDir is the VM's folder.
	VMDir string
	// VMPaths are files the VM needs; a disk holding one cannot be given.
	VMPaths []string
	// QMPPath is the VM's QMP socket.
	QMPPath string
	// Device is the Windows instance ID of the device.
	Device string
	// Mode is ModeUSB or ModeDisk; "" takes the device's own default.
	Mode string
	// ReadOnly serves a given disk without writes.
	ReadOnly bool
}

// ErrNotPluggedIn is what Prepare answers for a device Windows no longer lists.
var ErrNotPluggedIn = errors.New("usb: the device is not plugged in")

// Prepare checks that a device may be given the way asked and picks the port it
// goes on. What it returns is what Spawn starts.
func Prepare(ctx context.Context, o AttachOptions) (SessionOptions, error) {
	device, ok := findDevice(o.Device)
	if !ok {
		return SessionOptions{}, ErrNotPluggedIn
	}
	mode := o.Mode
	if mode == "" {
		mode = device.DefaultMode()
	}
	if mode != ModeUSB && mode != ModeDisk {
		return SessionOptions{}, fmt.Errorf("usb: unknown mode %q", mode)
	}
	if code := device.RefusalFor(mode); code != "" {
		return SessionOptions{}, fmt.Errorf("usb: %s cannot be given that way (%s)", device.Name, code)
	}
	now := time.Now()
	if port := PortOfDevice(o.VMDir, o.Device, now); port >= 0 {
		return SessionOptions{}, fmt.Errorf("usb: the device is given already, on port %d", port)
	}
	// A claim is a device being given whose session has not written its state
	// yet: the same device asked for twice in that window must not take two
	// ports, and its second session would unplug the first one's disk.
	if port := ClaimOfDevice(o.VMDir, o.Device); port >= 0 {
		return SessionOptions{}, fmt.Errorf("usb: the device is being given, on port %d", port)
	}
	port, release, ok := ClaimPort(o.VMDir, o.Device, now)
	if !ok {
		return SessionOptions{}, fmt.Errorf("usb: the VM takes at most %d USB devices at once", Ports)
	}
	if ok, reason := RedirSupported(ctx, o.QMPPath); !ok {
		release()
		return SessionOptions{}, fmt.Errorf("usb: this runtime cannot give a device to a VM (%s)", reason)
	}
	return SessionOptions{
		VMDir:    o.VMDir,
		Device:   o.Device,
		Port:     port,
		QMPPath:  o.QMPPath,
		Mode:     mode,
		ReadOnly: o.ReadOnly && mode == ModeDisk,
		VMPaths:  vmPathsFrom(o.VMDir, o.VMPaths...),
	}, nil
}

// SessionKind is the session that gives a device the way named.
func SessionKind(mode string) string {
	if mode == ModeDisk {
		return "disk"
	}
	return "forward"
}

// Stop asks the session that has a device to give it back. A port whose session
// has ended is asked too: that is how a stuck state is cleared.
func Stop(vmDir, instanceID string) error {
	port := PortOfDevice(vmDir, instanceID, time.Now())
	if port < 0 {
		for _, s := range States(vmDir) {
			if equalFold(s.Device, instanceID) {
				port = s.Port
				break
			}
		}
	}
	if port < 0 {
		return errors.New("usb: the VM does not have the device")
	}
	return AskStop(vmDir, port)
}

// RedirSupported reports whether the VM's QEMU has the usb-redir device, and
// why not where it does not.
func RedirSupported(ctx context.Context, qmpPath string) (bool, string) {
	jobCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := qmp.Dial(jobCtx, "unix", qmpPath)
	if err != nil {
		return false, "qmp"
	}
	defer conn.Close()
	if !conn.USBRedirSupported(jobCtx) {
		return false, "runtime"
	}
	return true, ""
}

// Find is one USB device as Windows lists it now.
func Find(instanceID string) (Device, bool) { return findDevice(instanceID) }

// findDevice is one USB device as Windows lists it now.
func findDevice(instanceID string) (Device, bool) {
	for _, d := range List() {
		if equalFold(d.InstanceID, instanceID) {
			return d, true
		}
	}
	return Device{}, false
}
