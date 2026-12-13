// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"sort"
	"time"
)

// ---- Transfers ----

func (h *redirHost) control(p *redirPacket) {
	hdr := p.Header
	requestType, request := hdr[2], hdr[1]
	value, index, length := u16(hdr, 4), u16(hdr, 6), u16(hdr, 8)
	incoming := requestType&0x80 != 0
	var buffer []byte
	if incoming {
		buffer = make([]byte, length)
	} else {
		buffer = p.Data
	}
	reply := func(r usbResult) {
		o := make([]byte, len(hdr))
		copy(o, hdr)
		o[3] = byte(r.Status)
		putU16(o, 8, r.Length)
		var data []byte
		if incoming {
			n := r.Length
			if n < 0 {
				n = 0
			}
			if n > len(buffer) {
				n = len(buffer)
			}
			data = buffer[:n]
		}
		_ = h.link.send(typeControlPacket, p.ID, o, data)
	}
	h.mu.Lock()
	dev := h.device
	h.mu.Unlock()
	if dev == nil {
		reply(usbResult{Status: statusIOError})
		return
	}
	if h.endpointType(endpointIndex(hdr[0])) != wireTypeControl || (!incoming && len(p.Data) != int(length)) {
		reply(usbResult{Status: statusInvalid})
		return
	}
	// Clearing an endpoint's halt is done through the host's driver, which keeps
	// its own record of the halt.
	if requestType == 0x02 && request == 1 && value == 0 && length == 0 {
		h.start(endpointIndex(hdr[0]), p.ID, func() *usbIO {
			return asyncStatus(func() (usbStatus, error) { return dev.ClearHalt(byte(index)) })
		}, reply, 0)
		return
	}
	setup := usbSetup{RequestType: requestType, Request: request, Value: value, Index: index, Length: length}
	h.start(endpointIndex(hdr[0]), p.ID, func() *usbIO { return dev.SubmitControl(setup, buffer) }, reply, len(buffer))
}

func (h *redirHost) bulk(p *redirPacket) {
	hdr := p.Header
	ep := hdr[0]
	length := int(u16(hdr, 2))
	if len(hdr) >= 10 {
		length |= int(u16(hdr, 8)) << 16
	}
	incoming := ep&0x80 != 0
	var buffer []byte
	if incoming {
		buffer = make([]byte, length)
	} else {
		buffer = p.Data
	}
	reply := func(r usbResult) {
		o := make([]byte, len(hdr))
		copy(o, hdr)
		o[1] = byte(r.Status)
		putU16(o, 2, r.Length&0xffff)
		if len(o) >= 10 {
			putU16(o, 8, r.Length>>16)
		}
		var data []byte
		if incoming {
			n := r.Length
			if n < 0 {
				n = 0
			}
			if n > len(buffer) {
				n = len(buffer)
			}
			data = buffer[:n]
		}
		_ = h.link.send(typeBulkPacket, p.ID, o, data)
	}
	h.mu.Lock()
	dev := h.device
	h.mu.Unlock()
	if dev == nil {
		reply(usbResult{Status: statusIOError})
		return
	}
	// A stream id is not zero only with bulk streams, which this end does not offer.
	if h.endpointType(endpointIndex(ep)) != wireTypeBulk || u32(hdr, 4) != 0 ||
		length > maxBulkTransfer || (!incoming && len(p.Data) != length) {
		reply(usbResult{Status: statusInvalid})
		return
	}
	h.start(endpointIndex(ep), p.ID, func() *usbIO { return dev.SubmitTransfer(ep, buffer) }, reply, len(buffer))
}

func (h *redirHost) interruptOut(p *redirPacket) {
	hdr := p.Header
	ep := hdr[0]
	length := int(u16(hdr, 2))
	reply := func(r usbResult) {
		o := make([]byte, len(hdr))
		copy(o, hdr)
		o[1] = byte(r.Status)
		putU16(o, 2, r.Length)
		_ = h.link.send(typeInterruptPacket, p.ID, o, nil)
	}
	h.mu.Lock()
	dev := h.device
	h.mu.Unlock()
	if dev == nil {
		reply(usbResult{Status: statusIOError})
		return
	}
	if ep&0x80 != 0 || h.endpointType(endpointIndex(ep)) != wireTypeInterrupt || len(p.Data) != length {
		reply(usbResult{Status: statusInvalid})
		return
	}
	data := p.Data
	h.start(endpointIndex(ep), p.ID, func() *usbIO { return dev.SubmitTransfer(ep, data) }, reply, len(data))
}

func (h *redirHost) endpointType(index int) byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.endpoints[index].typ
}

// start begins one transfer and arranges its answer. This runs on the reading
// goroutine alone, so the device gets the transfers of an endpoint in the
// guest's order; each answer waits for the one before it on that endpoint.
func (h *redirHost) start(index int, id uint64, begin func() *usbIO, reply func(usbResult), room int) {
	io := begin()
	h.mu.Lock()
	h.started++
	p := &pendingTransfer{index: index, order: h.started, reply: reply, io: io}
	h.transfers[id] = p
	e := &h.endpoints[index]
	prev := e.tail
	done := closedChan()
	if index < len(h.endpoints) {
		done = make(chan struct{})
		e.tail = done
	}
	h.mu.Unlock()

	go func() {
		<-prev
		var result usbResult
		select {
		case result = <-io.Result():
		case <-h.closed:
			result = usbResult{Status: statusCancelled}
		}
		// The guest's cancel and a device that left are answered where they
		// happen; what is left is this end's own time limit.
		if result.Status == statusCancelled {
			result.Status = statusTimeout
		}
		if result.Length < 0 || result.Length > room {
			result.Length = clamp(result.Length, 0, room)
		}
		h.mu.Lock()
		if !p.answered {
			p.answered = true
			if current, ok := h.transfers[id]; ok && current == p {
				delete(h.transfers, id)
			}
			p.reply(result)
		}
		h.mu.Unlock()
		if index < len(h.endpoints) {
			close(done)
		}
	}()
}

func (h *redirHost) cancel(id uint64) {
	h.mu.Lock()
	// Not finding it is no error: the transfer may have been answered while the
	// cancel was on its way.
	p, ok := h.transfers[id]
	if !ok {
		h.mu.Unlock()
		return
	}
	delete(h.transfers, id)
	p.answered = true
	p.reply(usbResult{Status: statusCancelled})
	h.mu.Unlock()
	p.io.Cancel()
}

// answerInOrder answers everything in flight that which picks, with status, in
// the order they were started. QEMU's usb-redir completes an answer the moment
// it arrives and asserts that it is the oldest packet on its endpoint
// (hw/usb/core.c, usb_packet_complete_one): one that overtakes an older one on
// the same endpoint ends QEMU.
func (h *redirHost) answerInOrder(which func(*pendingTransfer) bool, status usbStatus) []*pendingTransfer {
	var picked []*pendingTransfer
	for id, p := range h.transfers {
		if which(p) {
			picked = append(picked, p)
			delete(h.transfers, id)
		}
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].order < picked[j].order })
	for _, p := range picked {
		p.answered = true
		p.reply(usbResult{Status: status})
	}
	return picked
}

// abandon answers everything in flight with status and stops the receiving
// streams. The caller cancels what is returned, outside the lock.
func (h *redirHost) abandon(status usbStatus, streamsStalled bool) []*pendingTransfer {
	open := h.answerInOrder(func(*pendingTransfer) bool { return true }, status)
	for i := range h.endpoints {
		h.stopStream(i, endpointAddress(i), streamsStalled)
	}
	return open
}

// ---- Interrupt input: read all the time once the guest asks, as a host controller polls ----

func (h *redirHost) startReceiving(id uint64, ep byte) {
	h.mu.Lock()
	e := &h.endpoints[endpointIndex(ep)]
	status := statusSuccess
	switch {
	case h.device == nil:
		status = statusIOError
	case ep&0x80 == 0 || e.typ != wireTypeInterrupt:
		status = statusInvalid
	case e.receiving:
		// already running
	default:
		e.receiving = true
		e.stop = make(chan struct{})
		go h.receive(h.device, e, ep, e.stop)
	}
	_ = h.link.send(typeInterruptReceivingStatus, id, []byte{byte(status), ep}, nil)
	h.mu.Unlock()
}

func (h *redirHost) stopReceiving(id uint64, ep byte) {
	h.mu.Lock()
	h.stopStream(endpointIndex(ep), ep, false)
	_ = h.link.send(typeInterruptReceivingStatus, id, []byte{byte(statusSuccess), ep}, nil)
	h.mu.Unlock()
}

func (h *redirHost) stopStream(index int, ep byte, stalled bool) {
	e := &h.endpoints[index]
	if !e.receiving {
		return
	}
	close(e.stop)
	e.receiving = false
	e.stop = nil
	if stalled {
		_ = h.link.send(typeInterruptReceivingStatus, 0, []byte{byte(statusStall), ep}, nil)
	}
}

func (h *redirHost) receive(dev USBDevice, e *hostEndpoint, ep byte, stop chan struct{}) {
	// One packet a transfer: QEMU's device puts a report together from the
	// packets itself.
	size := int(e.maxPacket)
	if size <= 0 {
		size = 64
	}
	buffer := make([]byte, size)
	for {
		select {
		case <-stop:
			return
		case <-h.closed:
			return
		default:
		}
		io := dev.SubmitTransfer(ep, buffer)
		var result usbResult
		select {
		case result = <-io.Result():
		case <-stop:
			io.Cancel()
			return
		case <-h.closed:
			io.Cancel()
			return
		}
		stalled := result.Status == statusStall
		h.mu.Lock()
		if !e.receiving || e.stop != stop {
			h.mu.Unlock()
			return
		}
		if stalled {
			// QEMU's device starts the stream again when the guest next asks for input.
			e.receiving = false
			e.stop = nil
			_ = h.link.send(typeInterruptReceivingStatus, 0, []byte{byte(statusStall), ep}, nil)
			h.mu.Unlock()
			if status, err := dev.ClearHalt(ep); err != nil || status != statusSuccess {
				return
			}
			return
		}
		if h.link.peerPending() < streamBacklog {
			length := 0
			if result.Status == statusSuccess {
				length = clamp(result.Length, 0, len(buffer))
			}
			header := []byte{ep, byte(result.Status), byte(length), byte(length >> 8)}
			h.streamSeq++
			_ = h.link.send(typeInterruptPacket, h.streamSeq, header, buffer[:length])
		}
		h.mu.Unlock()
		// An endpoint that only fails must not spin.
		if result.Status != statusSuccess {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-stop:
				return
			case <-h.closed:
				return
			}
		}
	}
}

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

func clamp(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}
