//go:build !windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

// List returns nothing here: giving a device to a VM is Windows' own.
func List() []Device { return nil }

// Supported reports whether this build can give a device to a VM at all.
func Supported() bool { return false }
