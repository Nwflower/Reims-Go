//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
)

// The driver the elevated helper puts under a device while the VM has it:
// libusb-win32 1.4.0.2's amd64 libusb0.sys, unchanged, signed by its publisher
// and carrying Microsoft's hardware compatibility signature. Its source is
// under GPL-2.0-or-later; libusb-win32/COPYING_GPL.txt holds the text, and
// libusb-win32/README.md names the release it came from.
//
//go:embed libusb-win32/libusb0.sys
var bundledDriver []byte

// driverSHA256 is the one file this helper accepts: the program folder is the
// person's own and anyone could have put another file there.
const driverSHA256 = "cda0070fe4f7c5de5d3bb06fa6d7e29e6f6740c0f2fa319fb5c1af235d78d616"

// driverServiceName is libusb-win32's service name. The driver's device paths
// (\\.\libusb0-NNNN) do not depend on it, but an installation of libusb-win32
// that is already there owns it, and this helper leaves that one alone.
const driverServiceName = "libusb0"

// driverFileName is this program's copy in System32\drivers: a name of its own,
// so that an installation of libusb-win32 is never overwritten.
const driverFileName = "reimsgo-libusb0.sys"

// driverImagePath is the service's ImagePath, relative to %SystemRoot%.
const driverImagePath = `System32\drivers\` + driverFileName

// bundledDriverHash is the hash of the embedded driver file.
func bundledDriverHash() string {
	sum := sha256.Sum256(bundledDriver)
	return hex.EncodeToString(sum[:])
}

// bundledDriverUsable reports whether the embedded file is the expected one.
func bundledDriverUsable() bool { return bundledDriverHash() == driverSHA256 }
