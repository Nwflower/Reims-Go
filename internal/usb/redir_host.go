// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"sync"
)

// streamBacklog is how many packets may wait to be written before a receiving
// stream drops its own, as usbredirhost does: the guest is not reading.
const streamBacklog = 800

// hostEndpoint is what the guest was told about one endpoint, and what is in
// flight on it.
type hostEndpoint struct {
	typ       byte
	interval  byte
	iface     byte
	maxPacket uint16
	// tail is closed when the last transfer started here was answered: answers
	// go to the guest in the order the transfers were started.
	tail      chan struct{}
	receiving bool
	stop      chan struct{}
}

// pendingTransfer is one transfer in flight.
type pendingTransfer struct {
	index    int
	order    int64
	reply    func(usbResult)
	answered bool
	io       *usbIO
}

// redirHost is the host end of a usbredir connection: it presents one USB
// device to QEMU's usb-redir device and carries out what the guest asks of it.
// It follows what the usbredir project's own host (usbredirhost.c) does, with
// these differences: isochronous streams, bulk streams and buffered bulk input
// are not offered, and what a guest's port reset does is the device's own
// decision (USBDevice.Reset).
//
// A device can leave and another be attached on the same connection: QEMU's
// device stays in its guest port and shows the guest an unplug and a plug. That
// is how a device that re-enumerates, as an iPhone does when macOS switches its
// mode, is followed.
type redirHost struct {
	link *redirLink
	log  func(string)

	mu         sync.Mutex
	endpoints  [wireEndpoints]hostEndpoint
	transfers  map[uint64]*pendingTransfer
	alternates map[byte]byte
	device     USBDevice
	config     *usbConfiguration
	presented  bool
	started    int64
	streamSeq  uint64
	rejected   func()
	closed     chan struct{}
	closeOnce  sync.Once
}

func newRedirHost(link *redirLink, log func(string)) *redirHost {
	h := &redirHost{
		link:       link,
		log:        log,
		transfers:  map[uint64]*pendingTransfer{},
		alternates: map[byte]byte{},
		closed:     make(chan struct{}),
	}
	for i := range h.endpoints {
		h.endpoints[i].tail = closedChan()
	}
	return h
}

// OnRejected registers what to do when QEMU refuses the device it was shown.
func (h *redirHost) OnRejected(f func()) { h.mu.Lock(); h.rejected = f; h.mu.Unlock() }

// Presented reports whether the guest has been shown a device and not been told
// since that it left.
func (h *redirHost) Presented() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.presented
}

// Attach shows the guest this device. It leaves the guest when the device's
// Gone is closed or at Detach.
func (h *redirHost) Attach(dev USBDevice) error {
	h.mu.Lock()
	if h.device != nil {
		h.mu.Unlock()
		return errors.New("usb: a device is attached already")
	}
	h.device = dev
	h.alternates = map[byte]byte{}
	h.load(dev)
	if err := h.sendInfo(); err != nil {
		h.mu.Unlock()
		return err
	}
	d := dev.DeviceDescriptor()
	if len(d) < 18 {
		h.mu.Unlock()
		return errors.New("usb: the device descriptor is short")
	}
	connect := make([]byte, typeHeaderLength(typeDeviceConnect, h.link.ours, h.link.peerCaps()))
	connect[0] = byte(dev.Speed())
	connect[1], connect[2], connect[3] = d[4], d[5], d[6]
	copy(connect[4:8], d[8:12])
	if len(connect) >= 10 {
		copy(connect[8:10], d[12:14])
	}
	err := h.link.send(typeDeviceConnect, 0, connect, nil)
	h.presented = err == nil
	h.mu.Unlock()
	if err != nil {
		return err
	}
	go func() {
		<-dev.Gone()
		h.Detach(dev)
	}()
	return nil
}

// Detach takes the device from the guest. What is in flight is answered as
// cancelled first, as QEMU's device expects of a host that lets go.
func (h *redirHost) Detach(only USBDevice) {
	h.mu.Lock()
	if h.device == nil || (only != nil && h.device != only) {
		h.mu.Unlock()
		return
	}
	open := h.abandon(statusCancelled, false)
	h.device = nil
	h.config = nil
	if h.presented {
		h.presented = false
		_ = h.link.send(typeDeviceDisconnect, 0, nil, nil)
	}
	h.mu.Unlock()
	for _, p := range open {
		p.io.Cancel()
	}
}

// Run serves the guest until the connection closes.
func (h *redirHost) Run() {
	defer h.Detach(nil)
	for {
		p, err := h.link.read()
		if err != nil {
			if !errors.Is(err, errClosed) {
				h.log("usbredir: " + err.Error())
			}
			return
		}
		if p == nil {
			return
		}
		h.handle(p)
	}
}

// Close ends the host and everything it has in flight.
func (h *redirHost) Close() {
	h.closeOnce.Do(func() { close(h.closed) })
	h.link.close()
}

func (h *redirHost) handle(p *redirPacket) {
	switch p.Type {
	case typeReset:
		h.reset()
	case typeSetConfiguration:
		h.setConfiguration(p.ID, p.Header[0])
	case typeGetConfiguration:
		h.mu.Lock()
		status := statusIOError
		var value byte
		if h.device != nil {
			status = statusSuccess
			if h.config != nil {
				value = h.config.Value
			}
		}
		_ = h.link.send(typeConfigurationStatus, p.ID, []byte{byte(status), value}, nil)
		h.mu.Unlock()
	case typeSetAltSetting:
		h.setAltSetting(p.ID, p.Header[0], p.Header[1])
	case typeGetAltSetting:
		h.getAltSetting(p.ID, p.Header[0])
	case typeStartInterruptReceiving:
		h.startReceiving(p.ID, p.Header[0])
	case typeStopInterruptReceiving:
		h.stopReceiving(p.ID, p.Header[0])
	// No isochronous transfers yet: the guest's driver is told its stream failed.
	case typeStartIsoStream:
		_ = h.link.send(typeIsoStreamStatus, p.ID, []byte{byte(statusIOError), p.Header[0]}, nil)
	case typeStopIsoStream:
		_ = h.link.send(typeIsoStreamStatus, p.ID, []byte{byte(statusSuccess), p.Header[0]}, nil)
	case typeCancelDataPacket:
		h.cancel(p.ID)
	case typeControlPacket:
		h.control(p)
	case typeBulkPacket:
		h.bulk(p)
	case typeInterruptPacket:
		h.interruptOut(p)
	case typeFilterReject:
		h.mu.Lock()
		h.presented = false
		rejected := h.rejected
		h.mu.Unlock()
		h.log("QEMU refused the device")
		if rejected != nil {
			rejected()
		}
	// A second hello is ignored, as libusbredirparser does; a filter and an
	// isochronous packet have no use here.
	case typeHello, typeFilterFilter, typeIsoPacket:
	default:
		h.log("ignored usbredir packet type " + itoa(int(p.Type)))
	}
}

// ---- What the device is, as the guest is told ----

func (h *redirHost) load(dev USBDevice) {
	h.config = parseUSBConfiguration(dev.ActiveConfiguration())
	for i := range h.endpoints {
		e := &h.endpoints[i]
		e.typ = wireTypeInvalid
		if i&0x0f == 0 {
			e.typ = wireTypeControl
		}
		e.interval, e.iface, e.maxPacket = 0, 0, 0
	}
	if h.config == nil {
		return
	}
	for _, number := range h.config.Interfaces {
		h.loadInterface(dev, number)
	}
}

func (h *redirHost) loadInterface(dev USBDevice, number byte) {
	setting := h.config.Find(number, h.alternates[number])
	if setting == nil {
		return
	}
	for _, ep := range setting.Endpoints {
		if ep.Address&0x0f == 0 {
			continue
		}
		e := &h.endpoints[endpointIndex(ep.Address)]
		e.typ = ep.Type()
		e.iface = number
		// QEMU's device refuses a whole device for one interrupt or isochronous
		// endpoint with interval 0.
		e.interval = ep.Interval
		if e.interval == 0 && (e.typ == wireTypeInterrupt || e.typ == wireTypeIso) {
			e.interval = 1
		}
		size := int(ep.MaxPacketSize & 0x7ff)
		// A high-speed isochronous endpoint carries up to three packets a microframe.
		if dev.Speed() == speedHigh && e.typ == wireTypeIso {
			switch (ep.MaxPacketSize >> 11) & 3 {
			case 1:
				size *= 2
			case 2:
				size *= 3
			}
		}
		e.maxPacket = uint16(size)
	}
}

func (h *redirHost) sendInfo() error {
	info := make([]byte, 4+4*wireMaxInterfaces)
	var numbers []byte
	if h.config != nil {
		numbers = h.config.Interfaces
	}
	count := len(numbers)
	if count > wireMaxInterfaces {
		count = wireMaxInterfaces
	}
	putU32(info, 0, uint32(count))
	for i := 0; i < count; i++ {
		number := numbers[i]
		setting := h.config.Find(number, h.alternates[number])
		if setting == nil {
			setting = h.config.Find(number, 0)
		}
		info[4+i] = number
		if setting != nil {
			info[4+32+i] = setting.Class
			info[4+64+i] = setting.SubClass
			info[4+96+i] = setting.Protocol
		}
	}
	if err := h.link.send(typeInterfaceInfo, 0, info, nil); err != nil {
		return err
	}
	eps := make([]byte, typeHeaderLength(typeEpInfo, h.link.ours, h.link.peerCaps()))
	for i := 0; i < wireEndpoints; i++ {
		eps[i] = h.endpoints[i].typ
		eps[32+i] = h.endpoints[i].interval
		eps[64+i] = h.endpoints[i].iface
		if len(eps) >= 160 {
			putU16(eps, 96+2*i, int(h.endpoints[i].maxPacket))
		}
	}
	return h.link.send(typeEpInfo, 0, eps, nil)
}

func (h *redirHost) sendConfigurationStatus(id uint64, status usbStatus) {
	value := byte(0)
	if h.config != nil {
		value = h.config.Value
	}
	_ = h.link.send(typeConfigurationStatus, id, []byte{byte(status), value}, nil)
}

// ---- Requests that change the device's state: the guest's next packet waits for them ----

func (h *redirHost) reset() {
	h.mu.Lock()
	dev := h.device
	if dev == nil {
		h.mu.Unlock()
		return
	}
	open := h.abandon(statusCancelled, true)
	h.mu.Unlock()
	for _, p := range open {
		p.io.Cancel()
	}
	if status, err := dev.Reset(); err != nil || status != statusSuccess {
		h.log("the device did not come back from its reset")
		h.Detach(dev)
	}
}

func (h *redirHost) setConfiguration(id uint64, value byte) {
	h.mu.Lock()
	dev := h.device
	if dev == nil {
		h.sendConfigurationStatus(id, statusIOError)
		h.mu.Unlock()
		return
	}
	open := h.abandon(statusCancelled, false)
	h.mu.Unlock()
	for _, p := range open {
		p.io.Cancel()
	}
	// Asked of the device even where it is in this configuration already: by
	// USB's rules the request also returns every interface to its first setting
	// and clears the endpoints' halts.
	status, err := dev.SetConfiguration(value)
	if err != nil {
		status = statusIOError
	}
	h.mu.Lock()
	if h.device != dev {
		h.sendConfigurationStatus(id, statusIOError)
		h.mu.Unlock()
		return
	}
	h.alternates = map[byte]byte{}
	h.load(dev)
	_ = h.sendInfo()
	h.sendConfigurationStatus(id, status)
	h.mu.Unlock()
}

func (h *redirHost) setAltSetting(id uint64, number, alternate byte) {
	h.mu.Lock()
	dev := h.device
	if dev == nil || !h.config.HasInterface(number) {
		status := statusInvalid
		if dev == nil {
			status = statusIOError
		}
		_ = h.link.send(typeAltSettingStatus, id, []byte{byte(status), number, 0xff}, nil)
		h.mu.Unlock()
		return
	}
	belongs := func(i int) bool {
		e := &h.endpoints[i]
		return i&0x0f != 0 && e.typ != wireTypeInvalid && e.iface == number
	}
	for i := range h.endpoints {
		if belongs(i) {
			h.stopStream(i, endpointAddress(i), false)
		}
	}
	open := h.answerInOrder(func(p *pendingTransfer) bool { return belongs(p.index) }, statusCancelled)
	h.mu.Unlock()
	for _, p := range open {
		p.io.Cancel()
	}
	status, err := dev.SetInterface(number, alternate)
	if err != nil {
		status = statusIOError
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.device != dev {
		_ = h.link.send(typeAltSettingStatus, id, []byte{byte(statusIOError), number, 0xff}, nil)
		return
	}
	if status == statusSuccess {
		// The new setting may have fewer endpoints than the old: forget the
		// interface's, then read them again.
		for i := range h.endpoints {
			e := &h.endpoints[i]
			if e.iface == number && i&0x0f != 0 {
				e.typ, e.interval, e.iface, e.maxPacket = wireTypeInvalid, 0, 0, 0
			}
		}
		h.alternates[number] = alternate
		h.loadInterface(dev, number)
		_ = h.sendInfo()
	}
	_ = h.link.send(typeAltSettingStatus, id, []byte{byte(status), number, h.alternates[number]}, nil)
}

func (h *redirHost) getAltSetting(id uint64, number byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	known := h.device != nil && h.config.HasInterface(number)
	status := statusInvalid
	switch {
	case known:
		status = statusSuccess
	case h.device == nil:
		status = statusIOError
	}
	alternate := byte(0xff)
	if known {
		alternate = h.alternates[number]
	}
	_ = h.link.send(typeAltSettingStatus, id, []byte{byte(status), number, alternate}, nil)
}
