// Package usbredir implements a pure user-mode QEMU usb-redir (v0.7) loopback
// server that exposes physical FIDO2 / CTAPHID security keys (Usage Page
// 0xF1D0, e.g. YubiKey) to a QEMU guest over `-device usb-redir` without
// changing Windows USB drivers, installing UsbDk/WinUSB, or rebooting.
package usbredir

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// FIDOUsagePage is the USB HID Usage Page defined by the FIDO Alliance for CTAPHID.
const FIDOUsagePage uint16 = 0xF1D0

var (
	// ErrUnsupportedPlatform is returned on hosts where native FIDO2 HID bridging is not implemented.
	ErrUnsupportedPlatform = errors.New("driverless FIDO2 HID passthrough is currently supported on Windows only")
	// ErrDeviceNotFound is returned when no matching FIDO2 HID device is connected.
	ErrDeviceNotFound = errors.New("no matching FIDO2 security key (HID Usage Page 0xF1D0) found")
	// ErrAccessDenied is returned when Windows denies direct HID access (elevation required).
	ErrAccessDenied = errors.New("access denied opening FIDO2 HID device; run with Administrator privileges")

	reUSBID = regexp.MustCompile(`(?i)vid_([0-9a-f]{4})&pid_([0-9a-f]{4})`)
)

// USBID identifies a USB device by its 16-bit Vendor ID and Product ID.
type USBID struct {
	VendorID  uint16 `json:"vendor_id"`
	ProductID uint16 `json:"product_id"`
}

// String formats the USB ID as lowercase "vvvv:pppp".
func (id USBID) String() string {
	return fmt.Sprintf("%04x:%04x", id.VendorID, id.ProductID)
}

// ParseUSBID extracts a VID/PID pair from a Windows HID device path (e.g. "vid_1050&pid_0406").
func ParseUSBID(path string) (USBID, bool) {
	m := reUSBID.FindStringSubmatch(path)
	if len(m) != 3 {
		return USBID{}, false
	}
	v, err1 := strconv.ParseUint(m[1], 16, 16)
	p, err2 := strconv.ParseUint(m[2], 16, 16)
	if err1 != nil || err2 != nil {
		return USBID{}, false
	}
	return USBID{VendorID: uint16(v), ProductID: uint16(p)}, true
}

// ParseHexUint16 parses a 16-bit hexadecimal USB ID such as "0x1050" or "1050".
func ParseHexUint16(raw string) (uint16, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty USB ID")
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		return 0, fmt.Errorf("invalid 16-bit hex USB ID %q: %w", raw, err)
	}
	return uint16(v), nil
}

// Candidate describes a discovered host FIDO2 HID interface.
type Candidate struct {
	DevicePath         string `json:"device_path"`
	VendorID           uint16 `json:"vendor_id"`
	ProductID          uint16 `json:"product_id"`
	UsagePage          uint16 `json:"usage_page"`
	Usage              uint16 `json:"usage"`
	InputReportLength  int    `json:"input_report_length"`
	OutputReportLength int    `json:"output_report_length"`
	Product            string `json:"product,omitempty"`
}

// ID returns the candidate's VendorID/ProductID pair.
func (c Candidate) ID() USBID {
	return USBID{VendorID: c.VendorID, ProductID: c.ProductID}
}

// PacketTransport abstracts 64-byte CTAPHID packet I/O with a physical FIDO2 key.
type PacketTransport interface {
	io.Closer
	VendorID() uint16
	ProductID() uint16
	Manufacturer() string
	Product() string
	SerialNumber() string
	ReadPacket(ctx context.Context, dst []byte) (int, error)
	WritePacket(ctx context.Context, packet []byte) error
}
