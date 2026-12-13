//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import "unsafe"

// List returns the USB devices present, hubs and all; interfaces of a device are
// not listed on their own.
func List() []Device {
	var out []Device
	for _, id := range devtreeInstanceIDs("USB") {
		// A device, not one of its interfaces (…&MI_00) nor a root hub.
		if d, ok := deviceFromInstanceID(id); ok {
			out = append(out, d)
		}
	}
	return out
}

// Supported reports whether this build can give a device to a VM at all.
func Supported() bool { return true }

// devtreeChildNodes is the children of a device as node handles.
func devtreeChildNodes(node uint32) []uint32 {
	var out []uint32
	var child uint32
	rc, _, _ := procCMGetChild.Call(uintptr(unsafe.Pointer(&child)), uintptr(node), 0)
	if rc != crSuccess {
		return nil
	}
	for {
		out = append(out, child)
		var sibling uint32
		rc, _, _ = procCMGetSibling.Call(uintptr(unsafe.Pointer(&sibling)), uintptr(child), 0)
		if rc != crSuccess {
			return out
		}
		child = sibling
	}
}
