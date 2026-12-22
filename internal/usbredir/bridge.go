package usbredir

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
)

// Bridge serves a single physical FIDO2 PacketTransport to QEMU's `-device usb-redir`
// over a loopback TCP socket (`127.0.0.1:<port>`).
type Bridge struct {
	transport PacketTransport
	logf      func(string, ...any)
	ln        net.Listener
	port      int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	done   chan struct{}

	connected atomic.Bool
	closed    atomic.Bool
}

// StartBridge opens a single-use loopback TCP listener on an ephemeral port and
// serves transport to one QEMU usb-redir client. The listener closes as soon as
// that client connects so no other local process can attach afterward.
func StartBridge(transport PacketTransport, logf func(string, ...any)) (*Bridge, error) {
	if transport == nil {
		return nil, fmt.Errorf("usbredir transport is nil")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen loopback usb-redir: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Bridge{
		transport: transport,
		logf:      logf,
		ln:        ln,
		port:      ln.Addr().(*net.TCPAddr).Port,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	b.wg.Add(1)
	go b.acceptLoop()
	return b, nil
}

// Port returns the ephemeral loopback TCP port QEMU should connect to.
func (b *Bridge) Port() int { return b.port }

// Connected reports whether a QEMU usb-redir client is currently attached.
func (b *Bridge) Connected() bool { return b.connected.Load() }

// Done is closed when the single usb-redir session finishes or Close is called.
func (b *Bridge) Done() <-chan struct{} { return b.done }

// Close cancels active I/O, waits for all goroutines to exit, and closes the
// underlying HID transport so handles are never closed concurrently with I/O.
func (b *Bridge) Close() error {
	if b.closed.Swap(true) {
		return nil
	}
	b.cancel()
	_ = b.ln.Close()
	b.wg.Wait()
	return b.transport.Close()
}

func (b *Bridge) log(format string, args ...any) {
	if b.logf != nil {
		b.logf(format, args...)
	}
}

func (b *Bridge) acceptLoop() {
	defer b.wg.Done()
	defer close(b.done)
	conn, err := b.ln.Accept()
	// Close the listener immediately so only one client (the target QEMU VM) can connect.
	_ = b.ln.Close()
	if err != nil {
		return
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	b.connected.Store(true)
	b.log("usb-redir client connected on 127.0.0.1:%d", b.port)
	b.handleConn(conn)
	b.connected.Store(false)
	_ = conn.Close()
	b.log("usb-redir client disconnected")
}

type redirSession struct {
	bridge         *Bridge
	conn           net.Conn
	sendMu         sync.Mutex
	use64BitIDs    bool
	useBulkStreams bool
	configuration  byte
	interruptIn    atomic.Bool
}

func (b *Bridge) handleConn(conn net.Conn) {
	sessionCtx, sessionCancel := context.WithCancel(b.ctx)
	defer sessionCancel()

	// Unblock blocking reads when outer context is cancelled.
	stopClose := context.AfterFunc(sessionCtx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	s := &redirSession{
		bridge:        b,
		conn:          conn,
		configuration: 1,
	}
	if err := s.send(typeHello, 0, buildHelloPayload(), false); err != nil {
		return
	}

	var readerWG sync.WaitGroup
	helloReceived := false
	hdr := make([]byte, 16)

	defer func() {
		s.interruptIn.Store(false)
		sessionCancel()
		readerWG.Wait()
	}()

	for {
		hdrLen := 12
		if s.use64BitIDs {
			hdrLen = 16
		}
		if _, err := io.ReadFull(conn, hdr[:hdrLen]); err != nil {
			return
		}
		pktType := binary.LittleEndian.Uint32(hdr[0:4])
		length := binary.LittleEndian.Uint32(hdr[4:8])
		var id uint64
		if s.use64BitIDs {
			id = binary.LittleEndian.Uint64(hdr[8:16])
		} else {
			id = uint64(binary.LittleEndian.Uint32(hdr[8:12]))
		}
		if length > maxPacketBodyLen {
			b.log("usb-redir oversized packet (%d bytes), closing", length)
			return
		}
		var body []byte
		if length > 0 {
			body = make([]byte, length)
			if _, err := io.ReadFull(conn, body); err != nil {
				return
			}
		}

		if err := s.dispatch(sessionCtx, sessionCancel, pktType, id, body, &helloReceived, &readerWG); err != nil {
			return
		}
	}
}

func (s *redirSession) dispatch(
	ctx context.Context,
	cancel context.CancelFunc,
	pktType uint32,
	id uint64,
	body []byte,
	helloReceived *bool,
	readerWG *sync.WaitGroup,
) error {
	switch pktType {
	case typeHello:
		if *helloReceived {
			return nil
		}
		*helloReceived = true
		var peerCaps uint32
		if len(body) >= 68 {
			peerCaps = binary.LittleEndian.Uint32(body[64:68])
		}
		s.use64BitIDs = (peerCaps & cap64BitIDs) != 0
		s.useBulkStreams = (peerCaps & capBulkStreams) != 0

		if err := s.send(typeInterfaceInfo, 0, buildInterfaceInfoPayload(), s.use64BitIDs); err != nil {
			return err
		}
		if err := s.send(typeEpInfo, 0, buildEpInfoPayload(s.useBulkStreams), s.use64BitIDs); err != nil {
			return err
		}
		vid, pid := s.bridge.transport.VendorID(), s.bridge.transport.ProductID()
		if err := s.send(typeDeviceConnect, 0, buildDeviceConnectPayload(vid, pid), s.use64BitIDs); err != nil {
			return err
		}
		readerWG.Add(1)
		go s.hidReadLoop(ctx, cancel, readerWG)
		return nil

	case typeReset, typeCancelDataPacket:
		return nil

	case typeSetConfiguration:
		if len(body) >= 1 {
			s.configuration = body[0]
		} else {
			s.configuration = 1
		}
		if err := s.send(typeInterfaceInfo, 0, buildInterfaceInfoPayload(), s.use64BitIDs); err != nil {
			return err
		}
		if err := s.send(typeEpInfo, 0, buildEpInfoPayload(s.useBulkStreams), s.use64BitIDs); err != nil {
			return err
		}
		return s.send(typeConfigurationStatus, id, []byte{statusSuccess, s.configuration}, s.use64BitIDs)

	case typeGetConfiguration:
		return s.send(typeConfigurationStatus, id, []byte{statusSuccess, s.configuration}, s.use64BitIDs)

	case typeSetAltSetting:
		iface, alt := byte(0), byte(0)
		if len(body) >= 1 {
			iface = body[0]
		}
		if len(body) >= 2 {
			alt = body[1]
		}
		return s.send(typeAltSettingStatus, id, []byte{statusSuccess, iface, alt}, s.use64BitIDs)

	case typeGetAltSetting:
		iface := byte(0)
		if len(body) >= 1 {
			iface = body[0]
		}
		return s.send(typeAltSettingStatus, id, []byte{statusSuccess, iface, 0}, s.use64BitIDs)

	case typeStartInterruptReceiving:
		ep := byte(0x81)
		if len(body) >= 1 {
			ep = body[0]
		}
		s.interruptIn.Store(true)
		return s.send(typeInterruptReceivingStat, id, []byte{statusSuccess, ep}, s.use64BitIDs)

	case typeStopInterruptReceiving:
		ep := byte(0x81)
		if len(body) >= 1 {
			ep = body[0]
		}
		s.interruptIn.Store(false)
		return s.send(typeInterruptReceivingStat, id, []byte{statusSuccess, ep}, s.use64BitIDs)

	case typeControlPacket:
		return s.handleControlPacket(ctx, id, body)

	case typeInterruptPacket:
		return s.handleInterruptOut(ctx, id, body)
	}
	return nil
}

func (s *redirSession) hidReadLoop(ctx context.Context, cancel context.CancelFunc, wg *sync.WaitGroup) {
	defer wg.Done()
	pkt := make([]byte, 64)
	for ctx.Err() == nil {
		clear(pkt)
		n, err := s.bridge.transport.ReadPacket(ctx, pkt)
		if err != nil {
			if ctx.Err() == nil {
				s.bridge.log("usb-redir HID device disconnected: %v", err)
				_ = s.send(typeDeviceDisconnect, 0, nil, s.use64BitIDs)
				cancel()
			}
			return
		}
		if n <= 0 || !s.interruptIn.Load() {
			continue
		}
		payload := make([]byte, 4+64)
		payload[0] = 0x81
		payload[1] = statusSuccess
		binary.LittleEndian.PutUint16(payload[2:4], 64)
		copy(payload[4:], pkt)
		if err := s.send(typeInterruptPacket, 0, payload, s.use64BitIDs); err != nil {
			return
		}
	}
}

func (s *redirSession) handleInterruptOut(ctx context.Context, id uint64, body []byte) error {
	if len(body) < 4 {
		return nil
	}
	ep := body[0]
	reqLen := binary.LittleEndian.Uint16(body[2:4])
	avail := min(int(reqLen), len(body)-4)
	data := body[4 : 4+avail]

	status := statusSuccess
	if ep == 0x01 {
		pkt64 := make([]byte, 64)
		copy(pkt64, data)
		if err := s.bridge.transport.WritePacket(ctx, pkt64); err != nil {
			s.bridge.log("usb-redir HID write error: %v", err)
			status = statusIOError
		}
	} else {
		status = statusStall
	}

	reply := make([]byte, 4)
	reply[0] = ep
	reply[1] = status
	binary.LittleEndian.PutUint16(reply[2:4], reqLen)
	return s.send(typeInterruptPacket, id, reply, s.use64BitIDs)
}

func (s *redirSession) handleControlPacket(ctx context.Context, id uint64, body []byte) error {
	if len(body) < 10 {
		return nil
	}
	ep := body[0]
	req := body[1]
	reqType := body[2]
	value := binary.LittleEndian.Uint16(body[4:6])
	index := binary.LittleEndian.Uint16(body[6:8])
	reqLen := binary.LittleEndian.Uint16(body[8:10])

	isIn := (reqType & 0x80) != 0
	status := statusSuccess
	var data []byte

	switch {
	case isIn && req == 0x06: // GET_DESCRIPTOR
		descType := byte(value >> 8)
		descIdx := byte(value & 0xFF)
		t := s.bridge.transport
		switch descType {
		case 0x01:
			data = buildDeviceDescriptor(t.VendorID(), t.ProductID())
		case 0x02:
			data = buildConfigurationDescriptor()
		case 0x03:
			data = buildStringDescriptor(descIdx, t.Manufacturer(), t.Product(), t.SerialNumber())
		case 0x21:
			data = buildHIDDescriptor()
		case 0x22:
			data = fidoHIDReportDescriptor
		}
		if data == nil {
			status = statusStall
		}
	case isIn && req == 0x00: // GET_STATUS
		data = []byte{0x00, 0x00}
	case isIn && reqType == 0xA1 && req == 0x02: // HID GET_IDLE
		data = []byte{0x00}
	case isIn && reqType == 0xA1 && req == 0x03: // HID GET_PROTOCOL
		data = []byte{0x01}
	case !isIn && reqType == 0x21 && req == 0x09: // HID SET_REPORT over EP0
		avail := min(int(reqLen), len(body)-10)
		if avail <= 0 {
			status = statusStall
		} else {
			pkt64 := make([]byte, 64)
			copy(pkt64, body[10:10+avail])
			if err := s.bridge.transport.WritePacket(ctx, pkt64); err != nil {
				s.bridge.log("usb-redir EP0 SET_REPORT write error: %v", err)
				status = statusStall
			}
		}
	case !isIn && (req == 0x01 || req == 0x03 || req == 0x0A || req == 0x0B):
		// CLEAR/SET_FEATURE, SET_IDLE, SET_PROTOCOL
	default:
		status = statusStall
	}

	sendLen := 0
	if status == statusSuccess && isIn && len(data) > 0 {
		sendLen = min(len(data), int(reqLen))
	}
	reply := make([]byte, 10+sendLen)
	reply[0] = ep
	reply[1] = req
	reply[2] = reqType
	reply[3] = status
	binary.LittleEndian.PutUint16(reply[4:6], value)
	binary.LittleEndian.PutUint16(reply[6:8], index)
	binary.LittleEndian.PutUint16(reply[8:10], uint16(sendLen))
	if sendLen > 0 {
		copy(reply[10:], data[:sendLen])
	}
	return s.send(typeControlPacket, id, reply, s.use64BitIDs)
}

func (s *redirSession) send(pktType uint32, id uint64, payload []byte, use64BitIDs bool) error {
	frame := encodeFrame(pktType, id, payload, use64BitIDs)
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	_, err := s.conn.Write(frame)
	return err
}
