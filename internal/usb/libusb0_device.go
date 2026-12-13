//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// libusb0Device is a physical device given to the guest through libusb0.sys as
// an upper filter of the device: every request goes to the device's PDO, and
// Windows' own function driver above it is kept idle, its children disabled, by
// whoever set the filter. Transfers are overlapped I/O, so that those of several
// endpoints are in flight together and those of one endpoint reach the device in
// the order they were started.
type libusb0Device struct {
	drv        *libusb0
	instanceID string
	log        func(string)

	speed      usbSpeed
	descriptor []byte
	configs    [][]byte

	mu      sync.Mutex
	active  []byte
	claimed []byte

	gone      chan struct{}
	goneOnce  sync.Once
	closing   chan struct{}
	closeOnce sync.Once
}

// openLibusb0Device opens the libusb0 device at path (\\.\libusb0-NNNN), reads
// its descriptors and has libusb0 select configuration, the one Windows put the
// device in, so that libusb0 knows its pipes. instanceID, when given, is
// watched: the device has gone once Windows no longer has it present.
func openLibusb0Device(path string, configuration byte, instanceID string, log func(string)) (*libusb0Device, error) {
	if log == nil {
		log = func(string) {}
	}
	drv, err := openLibusb0(path, true)
	if err != nil {
		return nil, err
	}
	d := &libusb0Device{
		drv:        drv,
		instanceID: instanceID,
		log:        log,
		gone:       make(chan struct{}),
		closing:    make(chan struct{}),
	}
	device, err := drv.descriptor(1, 0, 18)
	if err != nil || len(device) != 18 {
		drv.close()
		return nil, errors.New("usb: the device descriptor could not be read")
	}
	d.descriptor = device
	d.configs = make([][]byte, int(device[17]))
	for i := range d.configs {
		head, err := drv.descriptor(2, byte(i), 9)
		if err != nil || len(head) != 9 {
			continue
		}
		full, err := drv.descriptor(2, byte(i), int(binary.LittleEndian.Uint16(head[2:])))
		if err == nil {
			d.configs[i] = full
		}
	}
	d.speed = d.speedFromDescriptors()
	if configuration != 0 {
		if status := d.selectConfiguration(configuration); status != statusSuccess {
			drv.close()
			return nil, fmt.Errorf("usb: libusb0 could not select configuration %d", configuration)
		}
	}
	go d.watch()
	return d, nil
}

// ---- what the host asks ----

func (d *libusb0Device) Speed() usbSpeed { return d.speed }

func (d *libusb0Device) DeviceDescriptor() []byte { return d.descriptor }

func (d *libusb0Device) ActiveConfiguration() []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active
}

func (d *libusb0Device) SetConfiguration(value byte) (usbStatus, error) {
	return d.selectConfiguration(value), nil
}

func (d *libusb0Device) SetInterface(number, alternate byte) (usbStatus, error) {
	_, err := d.drv.call(libusbCode(libusbFuncSetInterface, methodBuffered),
		libusbRequest(5000, uint32(number), uint32(alternate)), nil)
	switch {
	case err == nil:
		return statusSuccess, nil
	case errors.Is(err, windows.ERROR_OPERATION_ABORTED):
		return statusCancelled, nil
	}
	return statusStall, nil
}

func (d *libusb0Device) Control(setup usbSetup, data []byte) (usbResult, error) {
	res, err := d.rawControl(setup, data)
	if err != nil {
		return d.mapControlError(err), nil
	}
	return res, nil
}

func (d *libusb0Device) SubmitControl(setup usbSetup, data []byte) *usbIO {
	request := make([]byte, libusbRequestLength)
	putU32(request, 0, 5000)
	request[4] = setup.RequestType
	request[5] = setup.Request
	putU16(request, 6, int(setup.Value))
	putU16(request, 8, int(setup.Index))
	putU16(request, 10, int(setup.Length))
	room := data
	if len(room) > int(setup.Length) {
		room = room[:setup.Length]
	}
	code := libusbCode(libusbFuncControlWrite, methodInDirect)
	if setup.In() {
		code = libusbCode(libusbFuncControlRead, methodOutDirect)
	}
	return d.mapped(d.drv.submit(code, request, room), 0, len(room))
}

func (d *libusb0Device) SubmitTransfer(endpoint byte, data []byte) *usbIO {
	incoming := endpoint&0x80 != 0
	code := libusbCode(libusbFuncBulkWrite, methodInDirect)
	if incoming {
		code = libusbCode(libusbFuncBulkRead, methodOutDirect)
	}
	return d.mapped(d.drv.submit(code, libusbRequest(0, uint32(endpoint), 0, 0, 0, 0), data), endpoint, len(data))
}

func (d *libusb0Device) ClearHalt(endpoint byte) (usbStatus, error) {
	// libusb0's reset of a pipe clears the halt on the device and in Windows'
	// record of the pipe.
	if err := d.drv.resetEndpoint(endpoint); err != nil {
		return statusStall, nil
	}
	return statusSuccess, nil
}

// Reset is what a guest's port reset does to this device: nothing. A reset under
// Windows' own function driver, and of an iOS device at all, would change the
// device's state under its feet. The device keeps its address and configuration;
// the guest's next SET_CONFIGURATION finds it in it.
func (d *libusb0Device) Reset() (usbStatus, error) { return statusSuccess, nil }

func (d *libusb0Device) Gone() <-chan struct{} { return d.gone }

func (d *libusb0Device) Close() error {
	d.closeOnce.Do(func() { close(d.closing) })
	d.mu.Lock()
	claimed := append([]byte(nil), d.claimed...)
	d.claimed = nil
	d.mu.Unlock()
	for _, number := range claimed {
		_ = d.drv.releaseInterface(number)
	}
	// A completion still to come finds its event and buffer where it left them;
	// the handle goes after the driver was told to abort what it has.
	d.drv.close()
	d.goneOnce.Do(func() { close(d.gone) })
	return nil
}

// ---- configuration ----

func (d *libusb0Device) selectConfiguration(value byte) usbStatus {
	d.mu.Lock()
	claimed := append([]byte(nil), d.claimed...)
	d.claimed = nil
	d.mu.Unlock()
	for _, number := range claimed {
		_ = d.drv.releaseInterface(number)
	}
	if err := d.drv.setConfiguration(value); err != nil {
		return statusStall
	}
	active := []byte(nil)
	if value != 0 {
		active = configurationFor(d.configs, value)
	}
	d.mu.Lock()
	d.active = active
	var claimedNow []byte
	if config := parseUSBConfiguration(active); config != nil {
		for _, number := range config.Interfaces {
			if err := d.drv.claimInterface(number); err == nil {
				claimedNow = append(claimedNow, number)
			}
		}
	}
	d.claimed = claimedNow
	d.mu.Unlock()
	d.log(fmt.Sprintf("configuration %d, interfaces claimed: %v", value, claimedNow))
	return statusSuccess
}

// speedFromDescriptors tells the speed the descriptors imply: libusb0 1.4.0.2
// does not answer its query for it. A USB 3 device's endpoint 0 is 512 bytes
// (bMaxPacketSize0 9); a bulk endpoint of 512 bytes or an interrupt endpoint
// above 64 bytes is high speed; a device that has a device qualifier can run at
// high speed and is taken to.
func (d *libusb0Device) speedFromDescriptors() usbSpeed {
	dev := d.descriptor
	if len(dev) < 18 {
		return speedUnknown
	}
	if binary.LittleEndian.Uint16(dev[2:]) >= 0x0300 && dev[7] == 9 {
		return speedSuper
	}
	for _, bytes := range d.configs {
		config := parseUSBConfiguration(bytes)
		if config == nil {
			continue
		}
		for _, setting := range config.Settings {
			for _, e := range setting.Endpoints {
				size := e.MaxPacketSize & 0x7ff
				if e.Type() == wireTypeBulk && size >= 512 {
					return speedHigh
				}
				if e.Type() == wireTypeInterrupt && size > 64 {
					return speedHigh
				}
			}
		}
	}
	if binary.LittleEndian.Uint16(dev[2:]) >= 0x0200 {
		if q, err := d.drv.descriptor(6, 0, 10); err == nil && len(q) == 10 {
			return speedHigh
		}
	}
	// Low speed is not told apart from full speed here; the devices that run at
	// it (keyboards, mice) are not offered.
	return speedFull
}

// watch reports the device gone once Windows no longer has it present, or has it
// again from a later arrival: a device that re-enumerates (an iPhone switching
// its mode) can be gone and back between two looks.
func (d *libusb0Device) watch() {
	if d.instanceID == "" {
		return
	}
	arrival := devtreeArrival(d.instanceID)
	for {
		select {
		case <-d.closing:
			return
		case <-time.After(200 * time.Millisecond):
		}
		if !devtreePresent(d.instanceID) {
			d.log("the device left Windows")
			d.goneOnce.Do(func() { close(d.gone) })
			return
		}
		if now := devtreeArrival(d.instanceID); now != arrival {
			d.log("the device arrived again in Windows")
			d.goneOnce.Do(func() { close(d.gone) })
			return
		}
	}
}

// ---- errors ----

func (d *libusb0Device) rawControl(setup usbSetup, data []byte) (usbResult, error) {
	request := make([]byte, libusbRequestLength)
	putU32(request, 0, 5000)
	request[4] = setup.RequestType
	request[5] = setup.Request
	putU16(request, 6, int(setup.Value))
	putU16(request, 8, int(setup.Index))
	putU16(request, 10, int(setup.Length))
	room := data
	if len(room) > int(setup.Length) {
		room = room[:setup.Length]
	}
	code := libusbCode(libusbFuncControlWrite, methodInDirect)
	if setup.In() {
		code = libusbCode(libusbFuncControlRead, methodOutDirect)
	}
	n, err := d.drv.call(code, request, room)
	if err != nil {
		return usbResult{}, err
	}
	return usbResult{Status: statusSuccess, Length: n}, nil
}

func (d *libusb0Device) mapControlError(err error) usbResult {
	switch {
	case err == nil:
		return usbResult{Status: statusSuccess}
	case errors.Is(err, windows.ERROR_OPERATION_ABORTED):
		return usbResult{Status: statusCancelled}
	}
	if d.lost(err) {
		return usbResult{Status: statusIOError}
	}
	// A control request the device refuses ends in a stall of endpoint 0, which
	// ends with the next setup.
	return usbResult{Status: statusStall}
}

// mapped turns a raw transfer's answer into the one the guest is told: a failed
// transfer is a stall only when the device says its endpoint is halted.
func (d *libusb0Device) mapped(raw *usbIO, endpoint byte, room int) *usbIO {
	out := make(chan usbResult, 1)
	go func() {
		res := <-raw.Result()
		if res.Status != statusSuccess {
			status := d.transferFailure(endpoint)
			res = usbResult{Status: status}
		}
		if res.Length < 0 || res.Length > room {
			res.Length = clamp(res.Length, 0, room)
		}
		out <- res
		close(out)
	}()
	return &usbIO{result: out, cancel: raw.cancel}
}

func (d *libusb0Device) transferFailure(endpoint byte) usbStatus {
	if endpoint == 0 {
		return statusIOError
	}
	// Whether the device halted the endpoint is its own to say: GET_STATUS of
	// the endpoint.
	status := make([]byte, 2)
	res, err := d.rawControl(usbSetup{RequestType: 0x82, Request: 0, Value: 0, Index: uint16(endpoint), Length: 2}, status)
	if err == nil && res.Status == statusSuccess && res.Length == 2 && status[0]&1 != 0 {
		d.log(fmt.Sprintf("transfer on %02x failed: the endpoint is halted", endpoint))
		return statusStall
	}
	return statusIOError
}

// lost reports whether an error says the device is no longer there, and if so
// marks it gone at once: a guest answered with errors submits its reads again at
// once, hundreds in the 200 ms before watch would look.
func (d *libusb0Device) lost(err error) bool {
	var errno windows.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch uint32(errno) {
	case 1167, 2, 21, 22, 433: // device not connected, file not found, not ready, bad command, unexcepted
		select {
		case <-d.gone:
			return true
		default:
		}
		d.log(fmt.Sprintf("the device is no longer there (error %d)", uint32(errno)))
		d.goneOnce.Do(func() { close(d.gone) })
		return true
	}
	return false
}
