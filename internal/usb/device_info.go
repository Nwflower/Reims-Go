// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"fmt"
	"strings"
)

// Device is a USB device plugged into this computer, as Windows' device tree
// describes it. Reading this opens no device and sends none a request.
type Device struct {
	// InstanceID is Windows' name for this device in this port, or in any port
	// where the device has a serial number of its own.
	InstanceID string `json:"instance_id"`
	Vendor     uint16 `json:"vendor"`
	Product    uint16 `json:"product"`
	Name       string `json:"name"`
	// Manufacturer is what the device says, where it says anything.
	Manufacturer string `json:"manufacturer,omitempty"`
	// Service is the driver Windows runs the device with.
	Service string `json:"service,omitempty"`
	// Location is the chain of ports from the controller down to the device,
	// which stays the same while it stays in its port.
	Location string `json:"location,omitempty"`
	// Classes are Windows' device classes of the device and of everything below
	// it in the tree.
	Classes []string `json:"classes,omitempty"`
	// InterfaceClasses are the USB class codes of the device and its interfaces.
	InterfaceClasses []byte `json:"interface_classes,omitempty"`
	// HasSerial reports whether the instance name carries the device's own serial
	// number rather than one Windows made up for the port.
	HasSerial bool `json:"has_serial"`
	// Removable reports whether Windows takes the device for one that can be
	// unplugged; a laptop's built-in camera is not.
	Removable bool `json:"removable"`
}

// IDs is the device's vendor and product IDs as "vvvv:pppp".
func (d Device) IDs() string { return fmt.Sprintf("%04x:%04x", d.Vendor, d.Product) }

// AppleMobile reports an iPhone, iPad or iPod: Apple's vendor ID with a product
// ID of the range usbmuxd knows them by.
func (d Device) AppleMobile() bool {
	return d.Vendor == 0x05ac && (d.Product >= 0x1290 && d.Product <= 0x12af ||
		d.Product >= 0x1901 && d.Product <= 0x1905 || d.Product == 0x8600)
}

func (d Device) hasClass(name string) bool {
	for _, c := range d.Classes {
		if equalFold(c, name) {
			return true
		}
	}
	return false
}

func (d Device) hasInterfaceClass(code byte) bool {
	for _, c := range d.InterfaceClasses {
		if c == code {
			return true
		}
	}
	return false
}

// IsHub reports a hub: it carries other devices, which are listed themselves.
func (d Device) IsHub() bool {
	return d.hasInterfaceClass(0x09) || strings.HasPrefix(strings.ToLower(d.Service), "usbhub")
}

// KindCode is what the device is, for the list. The window and the command line
// translate it.
func (d Device) KindCode() string {
	switch {
	case d.AppleMobile():
		return "apple_mobile"
	case d.IsHub():
		return "hub"
	case d.hasClass("Keyboard") || d.hasClass("Mouse"):
		return "keyboard_mouse"
	case d.hasClass("Bluetooth") || d.hasInterfaceClass(0xe0):
		return "bluetooth"
	case d.IsStorage():
		return "storage"
	case d.hasClass("WPD") || d.hasInterfaceClass(0x06):
		return "phone_camera"
	case d.hasInterfaceClass(0x0e) || d.hasClass("Camera") || d.hasClass("Image"):
		return "camera"
	case d.hasInterfaceClass(0x01):
		return "audio"
	case d.hasInterfaceClass(0x07):
		return "printer"
	case d.hasInterfaceClass(0x0b):
		return "smart_card"
	case d.hasInterfaceClass(0x02) || d.hasInterfaceClass(0x0a) || d.hasClass("Net") || d.hasClass("Ports"):
		return "communications"
	case d.hasInterfaceClass(0x03):
		return "input"
	}
	return "other"
}

// Uas reports a disk that Windows runs with its USB Attached SCSI driver.
func (d Device) Uas() bool { return equalFold(d.Service, "UASPStor") }

// IsStorage reports a mass storage device: a stick, a disk enclosure, a card
// reader.
func (d Device) IsStorage() bool { return d.hasInterfaceClass(0x08) || d.hasClass("DiskDrive") }

// RefusalCode is why this device is not given to a VM as itself (USB
// forwarding), or "" where it may be: a hub carries other devices, and without
// the keyboard, the pointer or the Bluetooth adapter the person may be left
// unable to work this computer. A UAS disk can be given only as a disk.
func (d Device) RefusalCode() string {
	switch {
	case d.IsHub():
		return "hub"
	case d.hasClass("Keyboard") || d.hasClass("Mouse"):
		return "keyboard_mouse"
	// macOS asks a UAS disk for bulk streams, which QEMU's usb-redir does not
	// carry: it would turn the device away.
	case !d.AppleMobile() && (d.hasClass("Bluetooth") || d.hasInterfaceClass(0xe0)):
		return "bluetooth"
	case d.Uas():
		return "uas"
	}
	return ""
}

// DiskRefusalCode is why this device is not given to a VM as a disk (its disk
// served by Windows' own driver, the guest given a virtual USB disk), or ""
// where it may be. Only storage devices are; whether the disk itself may be
// given (not Windows' own, a medium in) the elevated helper decides when asked.
func (d Device) DiskRefusalCode() string {
	if d.IsHub() || d.hasClass("Keyboard") || d.hasClass("Mouse") {
		return d.RefusalCode()
	}
	if !d.IsStorage() {
		return "not_storage"
	}
	return ""
}

// CanBeDisk reports whether the device may be given as a disk.
func (d Device) CanBeDisk() bool { return d.DiskRefusalCode() == "" }

// CanBeUSB reports whether the device may be given as itself.
func (d Device) CanBeUSB() bool { return d.RefusalCode() == "" }

// Offered reports whether the device can be given at all, one way or the other.
func (d Device) Offered() bool { return d.CanBeDisk() || d.CanBeUSB() }

// DefaultMode is how the device is given unless the person chooses: a storage
// device as a disk, anything else as itself.
func (d Device) DefaultMode() string {
	if d.CanBeDisk() {
		return ModeDisk
	}
	return ModeUSB
}

// RefusalFor is why the device is not given the way named, or "".
func (d Device) RefusalFor(mode string) string {
	if mode == ModeDisk {
		return d.DiskRefusalCode()
	}
	return d.RefusalCode()
}

// NotOfferedCode is why the device is not offered at all, or "".
func (d Device) NotOfferedCode() string {
	if d.Offered() {
		return ""
	}
	if code := d.RefusalCode(); code != "" {
		return code
	}
	return d.DiskRefusalCode()
}
