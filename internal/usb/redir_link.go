// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// redirCapsWeOffer is what this end has. QEMU's device needs the endpoint
// sizes, 64-bit ids and 32-bit bulk lengths on an xHCI controller and rejects a
// peer without them. Not offered: bulk streams, buffered bulk input and the
// disconnect acknowledgement, which QEMU's device does not send.
const redirCapsWeOffer = capConnectDeviceVersion | capFilter | capEpInfoMaxPacketSize | capIDs64 | capBulkLength32

var errClosed = errors.New("usb: the usbredir connection is closed")

// redirLink is one usbredir connection: the hello exchange, packets in,
// packets out. Packets are written by one goroutine in the order they were
// sent, so a caller on any thread never interleaves with another. The outbound
// queue is unbounded, as libusbredirparser's own host keeps it.
type redirLink struct {
	stream io.ReadWriteCloser
	ours   redirCaps
	peer   redirCaps
	known  bool

	peerVersion string
	pending     atomic.Int64
	closeOnce   sync.Once
	closed      chan struct{}

	queueMu sync.Mutex
	queueCv *sync.Cond
	queue   [][]byte
	writer  sync.WaitGroup
}

// openRedirLink sends this end's hello and waits for the peer's. Nothing else
// may be sent before the peer's hello is in: until then neither end knows the
// other's capabilities, which set the length of every later header.
func openRedirLink(stream io.ReadWriteCloser, version string) (*redirLink, error) {
	l := &redirLink{
		stream: stream,
		ours:   redirCapsWeOffer,
		closed: make(chan struct{}),
	}
	l.queueCv = sync.NewCond(&l.queueMu)
	l.writer.Add(1)
	go l.writeLoop()

	header, data := helloPacket(version, l.ours)
	l.enqueue(frame(typeHello, 0, header, data, 12))
	hello, err := l.read()
	if err != nil {
		l.close()
		return nil, err
	}
	if hello == nil || hello.Type != typeHello {
		l.close()
		return nil, errors.New("usb: the usbredir peer did not begin with a hello")
	}
	return l, nil
}

// peerCaps is what the other end said it has; valid once the hello is in.
func (l *redirLink) peerCaps() redirCaps { return l.peer }

// peerPending is how many packets were sent and not yet written: a receiving
// stream drops its packets while the peer does not read.
func (l *redirLink) peerPending() int { return int(l.pending.Load()) }

// read returns the next packet, or nil where the peer closed the connection
// between two packets.
func (l *redirLink) read() (*redirPacket, error) {
	hdrLen := 12
	if l.known {
		hdrLen = headerLength(l.ours, l.peer)
	}
	head := make([]byte, hdrLen)
	if err := readFull(l.stream, head); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	t := redirType(binary.LittleEndian.Uint32(head))
	length := binary.LittleEndian.Uint32(head[4:])
	var id uint64
	if hdrLen == 16 {
		id = binary.LittleEndian.Uint64(head[8:])
	} else {
		id = uint64(binary.LittleEndian.Uint32(head[8:]))
	}
	typeLen := typeHeaderLength(t, l.ours, l.peer)
	if typeLen < 0 || int64(length) < int64(typeLen) || length > maxPacket {
		return nil, fmt.Errorf("usb: usbredir packet type %d with length %d is not valid", t, length)
	}
	header := make([]byte, typeLen)
	data := make([]byte, int(length)-typeLen)
	if err := readFull(l.stream, header); err != nil {
		return nil, err
	}
	if err := readFull(l.stream, data); err != nil {
		return nil, err
	}
	if t == typeHello && !l.known {
		end := 0
		for end < len(header) && header[end] != 0 {
			end++
		}
		l.peerVersion = string(header[:end])
		if len(data) >= 4 {
			l.peer = redirCaps(binary.LittleEndian.Uint32(data))
		}
		l.known = true
	}
	return &redirPacket{Type: t, ID: id, Header: header, Data: data}, nil
}

// send queues one packet. The type's header must have the length the two ends'
// capabilities give it.
func (l *redirLink) send(t redirType, id uint64, header, data []byte) error {
	if !l.known {
		return errors.New("usb: no usbredir packet may be sent before the peer's hello")
	}
	if want := typeHeaderLength(t, l.ours, l.peer); len(header) != want {
		return fmt.Errorf("usb: usbredir packet type %d has a header of %d bytes, want %d", t, len(header), want)
	}
	l.enqueue(frame(t, id, header, data, headerLength(l.ours, l.peer)))
	return nil
}

func (l *redirLink) enqueue(f []byte) {
	l.queueMu.Lock()
	select {
	case <-l.closed:
		l.queueMu.Unlock()
		return
	default:
	}
	l.queue = append(l.queue, f)
	l.pending.Add(1)
	l.queueCv.Signal()
	l.queueMu.Unlock()
}

func (l *redirLink) writeLoop() {
	defer l.writer.Done()
	for {
		l.queueMu.Lock()
		for len(l.queue) == 0 {
			select {
			case <-l.closed:
				l.queueMu.Unlock()
				return
			default:
			}
			l.queueCv.Wait()
		}
		f := l.queue[0]
		l.queue = l.queue[1:]
		l.queueMu.Unlock()

		if _, err := l.stream.Write(f); err != nil {
			l.close()
			return
		}
		l.pending.Add(-1)
	}
}

// close ends the connection: what is queued is dropped and the reader ends the
// session, as libusbredirparser's own host does.
func (l *redirLink) close() {
	l.closeOnce.Do(func() {
		close(l.closed)
		l.queueMu.Lock()
		l.queue = nil
		l.queueCv.Broadcast()
		l.queueMu.Unlock()
		_ = l.stream.Close()
	})
}

// readFull reads exactly len(buf) bytes.
func readFull(r io.Reader, buf []byte) error {
	for done := 0; done < len(buf); {
		n, err := r.Read(buf[done:])
		if n > 0 {
			done += n
		}
		if err != nil {
			return err
		}
	}
	return nil
}
