// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"time"
)

// DeviceView is one host device as the window's page or a listing shows it:
// what Windows says about it, what may be done with it, and whether this VM has
// it now.
type DeviceView struct {
	// Device is what Windows says about the device.
	Device Device `json:"device"`
	// Kind is what the device is, for the list's second line.
	Kind string `json:"kind"`
	// Refusal is why the device cannot be given as itself, or "".
	Refusal string `json:"refusal,omitempty"`
	// DiskRefusal is why the device cannot be given as a disk, or "".
	DiskRefusal string `json:"disk_refusal,omitempty"`
	// Offered reports whether the device can be given at all.
	Offered bool `json:"offered"`
	// DefaultMode is how the device is given unless the person chooses.
	DefaultMode string `json:"default_mode"`
	// Port is the VM's port that has the device, or -1.
	Port int `json:"port"`
	// Session is the state of the session that has the device, when one does.
	Session *SessionState `json:"session,omitempty"`
}

// StateView is one VM's USB state: the host's devices and the VM's ports.
type StateView struct {
	// Supported reports whether the host can give a device to a VM at all.
	Supported bool `json:"supported"`
	// SupportedReason is why it cannot, or "".
	SupportedReason string `json:"supported_reason,omitempty"`
	// Running reports whether the VM is running: a device is given to a running VM only.
	Running bool `json:"running"`
	// Ports is how many devices one VM may take at once.
	Ports int `json:"ports"`
	// UsedPorts is how many it has now.
	UsedPorts int          `json:"used_ports"`
	Devices   []DeviceView `json:"devices"`
	// Sessions are the ports' states, ended ones included, so that a page can
	// say how a device was given back.
	Sessions []SessionState `json:"sessions"`
}

// Inspect reads the host's devices and this VM's ports. A running VM is asked
// whether its QEMU can take a usb-redir device; a stopped one is not, since
// there is nothing to ask.
func Inspect(ctx context.Context, vmDir, qmpPath string, running bool) StateView {
	view := StateView{Ports: Ports, Running: running}
	view.Supported, view.SupportedReason = Supported(), ""
	if !view.Supported {
		view.SupportedReason = "platform"
	} else if running {
		if ok, reason := RedirSupported(ctx, qmpPath); !ok {
			view.Supported, view.SupportedReason = false, reason
		}
	}
	view.Sessions = States(vmDir)
	now := time.Now()
	held := map[int]bool{}
	for _, s := range view.Sessions {
		if s.Alive(now) {
			view.UsedPorts++
			held[s.Port] = true
		}
	}
	for _, device := range List() {
		entry := DeviceView{
			Device:      device,
			Kind:        device.KindCode(),
			Refusal:     device.RefusalCode(),
			DiskRefusal: device.DiskRefusalCode(),
			Offered:     device.Offered(),
			DefaultMode: device.DefaultMode(),
			Port:        -1,
		}
		for i := range view.Sessions {
			s := view.Sessions[i]
			if held[s.Port] && equalFold(s.Device, device.InstanceID) {
				entry.Port = s.Port
				session := s
				entry.Session = &session
				break
			}
		}
		view.Devices = append(view.Devices, entry)
	}
	return view
}
