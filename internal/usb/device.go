// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import "encoding/binary"

// usbSetup is the eight bytes that begin a control transfer.
type usbSetup struct {
	RequestType byte
	Request     byte
	Value       uint16
	Index       uint16
	Length      uint16
}

// In reports whether the transfer brings data from the device.
func (s usbSetup) In() bool { return s.RequestType&0x80 != 0 }

// usbResult is how a transfer ended and how many bytes it moved.
type usbResult struct {
	Status usbStatus
	Length int
}

// usbIO is a transfer that was handed to the device and not answered yet. The
// device must have taken the request before Submit returns: the caller starts
// the transfers of one endpoint in the guest's order and relies on that.
type usbIO struct {
	result <-chan usbResult
	cancel func()
}

// Result is the transfer's answer.
func (io *usbIO) Result() <-chan usbResult { return io.result }

// Cancel aborts the transfer; it then ends as cancelled or with an I/O error.
func (io *usbIO) Cancel() {
	if io.cancel != nil {
		io.cancel()
	}
}

// USBDevice is a USB device the guest is given: a physical one behind a Windows
// driver, or a simulated one in the tests.
type USBDevice interface {
	Speed() usbSpeed
	// DeviceDescriptor is the device descriptor, 18 bytes.
	DeviceDescriptor() []byte
	// ActiveConfiguration is the descriptor of the configuration the device is
	// in with all that follows it, or empty while it is in none.
	ActiveConfiguration() []byte
	SetConfiguration(value byte) (usbStatus, error)
	SetInterface(number, alternate byte) (usbStatus, error)
	// Control runs a control transfer; data is what goes out, or the room for
	// what comes in.
	Control(setup usbSetup, data []byte) (usbResult, error)
	// SubmitControl hands a control transfer to the device and answers later.
	SubmitControl(setup usbSetup, data []byte) *usbIO
	// SubmitTransfer hands a bulk or interrupt transfer to the device and
	// answers later. An empty data on an OUT endpoint is a zero-length packet.
	SubmitTransfer(endpoint byte, data []byte) *usbIO
	// ClearHalt clears an endpoint's halt on the device and in the driver.
	ClearHalt(endpoint byte) (usbStatus, error)
	// Reset is what a guest's port reset does to this device.
	Reset() (usbStatus, error)
	// Gone is closed when the device has left the host.
	Gone() <-chan struct{}
	Close() error
}

// usbEndpoint is one endpoint descriptor.
type usbEndpoint struct {
	Address       byte
	Attributes    byte
	MaxPacketSize uint16
	Interval      byte
}

// Type is the endpoint's transfer type.
func (e usbEndpoint) Type() byte { return e.Attributes & 3 }

// usbAltSetting is one interface setting with its endpoints.
type usbAltSetting struct {
	Interface byte
	Alternate byte
	Class     byte
	SubClass  byte
	Protocol  byte
	Endpoints []usbEndpoint
}

// usbConfiguration is a configuration descriptor taken apart. A descriptor from
// a device is not trusted: a length that leads nowhere ends the parse.
type usbConfiguration struct {
	Value    byte
	Settings []usbAltSetting
	// Interfaces are the interface numbers, in the order the descriptor names them.
	Interfaces []byte
}

// Find returns the setting of an interface, or nil.
func (c *usbConfiguration) Find(number, alternate byte) *usbAltSetting {
	if c == nil {
		return nil
	}
	for i := range c.Settings {
		if c.Settings[i].Interface == number && c.Settings[i].Alternate == alternate {
			return &c.Settings[i]
		}
	}
	return nil
}

// HasInterface reports whether the descriptor names the interface.
func (c *usbConfiguration) HasInterface(number byte) bool {
	if c == nil {
		return false
	}
	for _, n := range c.Interfaces {
		if n == number {
			return true
		}
	}
	return false
}

// parseUSBConfiguration takes a configuration descriptor apart.
func parseUSBConfiguration(b []byte) *usbConfiguration {
	if len(b) < 9 || b[0] < 9 || b[1] != 2 {
		return nil
	}
	var settings []usbAltSetting
	var endpoints []usbEndpoint
	for at := int(b[0]); at+2 <= len(b); {
		length := int(b[at])
		if length < 2 || at+length > len(b) {
			break
		}
		switch {
		case b[at+1] == 4 && length >= 9:
			endpoints = nil
			settings = append(settings, usbAltSetting{
				Interface: b[at+2], Alternate: b[at+3],
				Class: b[at+5], SubClass: b[at+6], Protocol: b[at+7],
			})
		case b[at+1] == 5 && length >= 7 && settings != nil:
			endpoints = append(endpoints, usbEndpoint{
				Address: b[at+2], Attributes: b[at+3],
				MaxPacketSize: binary.LittleEndian.Uint16(b[at+4:]),
				Interval:      b[at+6],
			})
			settings[len(settings)-1].Endpoints = endpoints
		}
		at += length
	}
	c := &usbConfiguration{Value: b[5], Settings: settings}
	seen := map[byte]bool{}
	for _, s := range settings {
		if !seen[s.Interface] {
			seen[s.Interface] = true
			c.Interfaces = append(c.Interfaces, s.Interface)
		}
	}
	return c
}

// configurationFor finds the configuration descriptor with this value.
func configurationFor(descriptors [][]byte, value byte) []byte {
	for _, d := range descriptors {
		if len(d) >= 9 && d[5] == value {
			return d
		}
	}
	return nil
}
