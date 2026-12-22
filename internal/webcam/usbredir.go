package webcam

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pktHello               uint32 = 0
	pktDeviceConnect       uint32 = 1
	pktReset               uint32 = 3
	pktInterfaceInfo       uint32 = 4
	pktEpInfo              uint32 = 5
	pktSetConfiguration    uint32 = 6
	pktGetConfiguration    uint32 = 7
	pktConfigurationStatus uint32 = 8
	pktSetAltSetting       uint32 = 9
	pktGetAltSetting       uint32 = 10
	pktAltSettingStatus    uint32 = 11
	pktStartIsoStream      uint32 = 12
	pktStopIsoStream       uint32 = 13
	pktIsoStreamStatus     uint32 = 14
	pktCancelDataPacket    uint32 = 21

	pktControlPacket uint32 = 100
	pktBulkPacket    uint32 = 101

	capConnectDeviceVersion uint32 = 1 << 1
	capEpInfoMaxPacketSize  uint32 = 1 << 4
	cap64BitsIDs            uint32 = 1 << 5
	cap32BitsBulkLength     uint32 = 1 << 6

	ourCaps = capConnectDeviceVersion | capEpInfoMaxPacketSize | cap64BitsIDs | cap32BitsBulkLength

	epTypeControl uint8 = 0
	epTypeBulk    uint8 = 2
	epTypeInvalid uint8 = 0xFF
	speedHigh     uint8 = 2

	statusSuccess   uint8 = 0
	statusCancelled uint8 = 1
	statusStall     uint8 = 4

	defaultBulkIdleTimeout   = 1800 * time.Millisecond
	defaultFirstFrameTimeout = 600 * time.Millisecond
)

func epIdx(ep uint8) int {
	return int(ep&0x0F) | int((ep&0x80)>>3)
}

// SessionStats tracks live counters for a single usbredir session.
type SessionStats struct {
	FramesSent  atomic.Uint64
	BytesSent   atomic.Uint64
	PacketsSent atomic.Uint64
	Streaming   atomic.Bool
}

type pendingBulkReq struct {
	id         uint64
	ep         uint8
	streamID   uint32
	length     uint32
	cancelled  atomic.Bool
	replied    atomic.Bool
	cancelCh   chan struct{}
	cancelOnce sync.Once
}

func (r *pendingBulkReq) cancel() {
	r.cancelled.Store(true)
	r.cancelOnce.Do(func() { close(r.cancelCh) })
}

// RedirSession serves one QEMU usbredir connection using UVC 1.00 Bulk transport.
type RedirSession struct {
	conn              net.Conn
	uvc               *UVCDevice
	source            FrameSource
	stats             *SessionStats
	logf              func(string, ...any)
	idleTimeout       time.Duration
	firstFrameTimeout time.Duration
	openRetryDelays   []time.Duration

	use64BitIDs     bool
	hasEPMaxPkt     bool
	hasConnDevVer   bool
	has32BitBulkLen bool

	writeMu sync.Mutex

	bulkMu      sync.Mutex
	bulkQueue   chan *pendingBulkReq
	bulkByID    map[uint64]*pendingBulkReq
	bulkResetCh chan struct{}
	bulkStop    context.CancelFunc
	bulkDone    chan struct{}
	bulkSlicer  *FrameSlicer
	slicerGen   atomic.Uint64
}

// NewRedirSession builds a Bulk-only usbredir session on conn.
func NewRedirSession(conn net.Conn, source FrameSource, stats *SessionStats, logf func(string, ...any)) *RedirSession {
	if stats == nil {
		stats = &SessionStats{}
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return &RedirSession{
		conn:              conn,
		uvc:               NewUVCDevice(logf),
		source:            source,
		stats:             stats,
		logf:              logf,
		idleTimeout:       defaultBulkIdleTimeout,
		firstFrameTimeout: defaultFirstFrameTimeout,
		openRetryDelays:   []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second},
		bulkQueue:         make(chan *pendingBulkReq, 64),
		bulkByID:          make(map[uint64]*pendingBulkReq),
		bulkResetCh:       make(chan struct{}, 1),
	}
}

// Run performs the usbredir handshake, announces the UVC Bulk device, and
// processes packets until ctx is cancelled or the peer disconnects.
func (s *RedirSession) Run(ctx context.Context) error {
	defer s.stopBulkWorker()
	defer s.stats.Streaming.Store(false)
	defer s.conn.Close()

	stopClose := context.AfterFunc(ctx, func() { _ = s.conn.Close() })
	defer stopClose()

	if err := s.handshake(); err != nil {
		return err
	}
	if err := s.announceDevice(); err != nil {
		return err
	}
	if s.logf != nil {
		s.logf("webcam: announced UVC Bulk device %04x:%04x", cameraVID, cameraPID)
	}
	s.startBulkWorker(ctx)

	for {
		pktType, id, payload, err := s.readPacket(s.use64BitIDs)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("read usbredir packet: %w", err)
		}
		if err := s.handlePacket(pktType, id, payload); err != nil {
			return fmt.Errorf("handle usbredir packet %d: %w", pktType, err)
		}
	}
}

func (s *RedirSession) handshake() error {
	var hello [68]byte
	copy(hello[:64], "reims-webcam 1.0")
	binary.LittleEndian.PutUint32(hello[64:68], ourCaps)
	if err := s.writePacketRaw(pktHello, 0, hello[:], false); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}
	pktType, _, payload, err := s.readPacket(false)
	if err != nil {
		return fmt.Errorf("read peer hello: %w", err)
	}
	if pktType != pktHello {
		return fmt.Errorf("expected hello (0), got %d", pktType)
	}
	var peerCaps uint32
	if len(payload) >= 68 {
		peerCaps = binary.LittleEndian.Uint32(payload[64:68])
	}
	common := ourCaps & peerCaps
	s.hasConnDevVer = (common & capConnectDeviceVersion) != 0
	s.hasEPMaxPkt = (common & capEpInfoMaxPacketSize) != 0
	s.use64BitIDs = (common & cap64BitsIDs) != 0
	s.has32BitBulkLen = (common & cap32BitsBulkLength) != 0
	return nil
}

func (s *RedirSession) announceDevice() error {
	var ii [132]byte
	binary.LittleEndian.PutUint32(ii[0:4], 2)
	ii[4], ii[5] = 0, 1
	ii[36], ii[37] = 0x0E, 0x0E
	ii[68], ii[69] = 0x01, 0x02
	if err := s.writePacket(pktInterfaceInfo, 0, ii[:]); err != nil {
		return fmt.Errorf("send interface_info: %w", err)
	}

	epSize := 96
	if s.hasEPMaxPkt {
		epSize = 160
	}
	ep := make([]byte, epSize)
	for i := range 32 {
		ep[i] = epTypeInvalid
	}
	for _, idx := range []int{epIdx(0x00), epIdx(0x80)} {
		ep[idx] = epTypeControl
		if s.hasEPMaxPkt {
			binary.LittleEndian.PutUint16(ep[96+idx*2:98+idx*2], 64)
		}
	}
	vsIdx := epIdx(bulkEPAddr)
	ep[vsIdx] = epTypeBulk
	ep[32+vsIdx] = 0
	ep[64+vsIdx] = 1
	if s.hasEPMaxPkt {
		binary.LittleEndian.PutUint16(ep[96+vsIdx*2:98+vsIdx*2], bulkMaxPkt)
	}
	if err := s.writePacket(pktEpInfo, 0, ep); err != nil {
		return fmt.Errorf("send ep_info: %w", err)
	}

	dcSize := 8
	if s.hasConnDevVer {
		dcSize = 10
	}
	dc := make([]byte, dcSize)
	dc[0] = speedHigh
	dc[1], dc[2], dc[3] = 0xEF, 0x02, 0x01
	binary.LittleEndian.PutUint16(dc[4:6], cameraVID)
	binary.LittleEndian.PutUint16(dc[6:8], cameraPID)
	if s.hasConnDevVer {
		binary.LittleEndian.PutUint16(dc[8:10], cameraBCD)
	}
	return s.writePacket(pktDeviceConnect, 0, dc)
}

func (s *RedirSession) handlePacket(pktType uint32, id uint64, payload []byte) error {
	switch pktType {
	case pktReset:
		s.resetBulkState()
		s.uvc.Reset()
		return nil
	case pktSetConfiguration:
		var cfg uint8
		if len(payload) >= 1 {
			cfg = payload[0]
		}
		s.uvc.SetConfiguration(cfg)
		return s.writePacket(pktConfigurationStatus, id, []byte{statusSuccess, cfg})
	case pktGetConfiguration:
		return s.writePacket(pktConfigurationStatus, id, []byte{statusSuccess, s.uvc.GetConfiguration()})
	case pktSetAltSetting:
		var intf, alt uint8
		if len(payload) >= 2 {
			intf, alt = payload[0], payload[1]
		}
		s.uvc.SetAltSetting(intf, alt)
		return s.writePacket(pktAltSettingStatus, id, []byte{statusSuccess, intf, alt})
	case pktGetAltSetting:
		var intf uint8
		if len(payload) >= 1 {
			intf = payload[0]
		}
		return s.writePacket(pktAltSettingStatus, id, []byte{statusSuccess, intf, s.uvc.GetAltSetting(intf)})
	case pktStartIsoStream, pktStopIsoStream:
		var ep uint8
		if len(payload) >= 1 {
			ep = payload[0]
		}
		status := statusStall
		if pktType == pktStopIsoStream {
			status = statusSuccess
		}
		return s.writePacket(pktIsoStreamStatus, id, []byte{status, ep})
	case pktCancelDataPacket:
		s.cancelBulkReq(id)
		return nil
	case pktControlPacket:
		return s.handleControlPacket(id, payload)
	case pktBulkPacket:
		return s.handleBulkPacket(id, payload)
	default:
		return nil
	}
}

func (s *RedirSession) handleControlPacket(id uint64, payload []byte) error {
	if len(payload) < 10 {
		return fmt.Errorf("short control packet: %d bytes", len(payload))
	}
	req := ControlRequest{
		Endpoint:    payload[0],
		Request:     payload[1],
		RequestType: payload[2],
		Value:       binary.LittleEndian.Uint16(payload[4:6]),
		Index:       binary.LittleEndian.Uint16(payload[6:8]),
		Length:      binary.LittleEndian.Uint16(payload[8:10]),
		Data:        payload[10:],
	}
	isIn := (req.RequestType & 0x80) != 0
	respData, status := s.uvc.HandleControl(req)
	if req.RequestType == 0x02 && req.Request == 0x01 && req.Value == 0 && req.Index == uint16(bulkEPAddr) {
		// macOS sends CLEAR_FEATURE(ENDPOINT_HALT) both before streaming and on stop.
		// Reset slicer state without prematurely closing the camera; idle timeout turns off LED.
		s.resetBulkSlicer()
	}

	if isIn {
		if status != statusSuccess {
			respData = nil
		} else if len(respData) > int(req.Length) {
			respData = respData[:req.Length]
		}
		reply := make([]byte, 10+len(respData))
		reply[0], reply[1], reply[2], reply[3] = req.Endpoint, req.Request, req.RequestType, status
		binary.LittleEndian.PutUint16(reply[4:6], req.Value)
		binary.LittleEndian.PutUint16(reply[6:8], req.Index)
		binary.LittleEndian.PutUint16(reply[8:10], uint16(len(respData)))
		copy(reply[10:], respData)
		return s.writePacket(pktControlPacket, id, reply)
	}
	reply := make([]byte, 10)
	reply[0], reply[1], reply[2], reply[3] = req.Endpoint, req.Request, req.RequestType, status
	binary.LittleEndian.PutUint16(reply[4:6], req.Value)
	binary.LittleEndian.PutUint16(reply[6:8], req.Index)
	if status == statusSuccess {
		binary.LittleEndian.PutUint16(reply[8:10], uint16(len(req.Data)))
	}
	return s.writePacket(pktControlPacket, id, reply)
}

func (s *RedirSession) handleBulkPacket(id uint64, payload []byte) error {
	hdrLen := 8
	if s.has32BitBulkLen {
		hdrLen = 10
	}
	if len(payload) < hdrLen {
		return fmt.Errorf("short bulk packet: %d bytes", len(payload))
	}
	ep := payload[0]
	length := uint32(binary.LittleEndian.Uint16(payload[2:4]))
	streamID := binary.LittleEndian.Uint32(payload[4:8])
	if s.has32BitBulkLen {
		length |= uint32(binary.LittleEndian.Uint16(payload[8:10])) << 16
	}
	if ep != bulkEPAddr {
		return s.sendBulkReply(id, ep, streamID, statusStall, nil)
	}
	req := &pendingBulkReq{
		id:       id,
		ep:       ep,
		streamID: streamID,
		length:   length,
		cancelCh: make(chan struct{}),
	}
	s.bulkMu.Lock()
	s.bulkByID[id] = req
	s.bulkMu.Unlock()
	select {
	case s.bulkQueue <- req:
	default:
		return s.finishBulkReq(req, statusCancelled, nil)
	}
	return nil
}

func (s *RedirSession) finishBulkReq(req *pendingBulkReq, status uint8, data []byte) error {
	if !req.replied.CompareAndSwap(false, true) {
		return nil
	}
	s.bulkMu.Lock()
	delete(s.bulkByID, req.id)
	s.bulkMu.Unlock()
	return s.sendBulkReply(req.id, req.ep, req.streamID, status, data)
}

func (s *RedirSession) sendBulkReply(id uint64, ep uint8, streamID uint32, status uint8, data []byte) error {
	hdrLen := 8
	if s.has32BitBulkLen {
		hdrLen = 10
	}
	buf := make([]byte, hdrLen+len(data))
	buf[0], buf[1] = ep, status
	binary.LittleEndian.PutUint16(buf[2:4], uint16(len(data)))
	binary.LittleEndian.PutUint32(buf[4:8], streamID)
	if s.has32BitBulkLen {
		binary.LittleEndian.PutUint16(buf[8:10], uint16(len(data)>>16))
	}
	copy(buf[hdrLen:], data)
	return s.writePacket(pktBulkPacket, id, buf)
}

func (s *RedirSession) startBulkWorker(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	s.bulkMu.Lock()
	s.bulkStop = cancel
	s.bulkDone = done
	s.bulkSlicer = NewFrameSlicer(int(bulkMaxXfr))
	s.bulkMu.Unlock()
	go func() {
		defer close(done)
		s.runBulkWorker(ctx)
	}()
}

func (s *RedirSession) stopBulkWorker() {
	s.bulkMu.Lock()
	cancel := s.bulkStop
	done := s.bulkDone
	s.bulkStop = nil
	s.bulkDone = nil
	s.bulkMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	s.source.Close()
}

func (s *RedirSession) resetBulkSlicer() {
	s.slicerGen.Add(1)
	s.bulkMu.Lock()
	if s.bulkSlicer != nil {
		s.bulkSlicer.Reset()
	}
	s.bulkMu.Unlock()
}

func (s *RedirSession) resetBulkState() {
	s.slicerGen.Add(1)
	s.bulkMu.Lock()
	for id, req := range s.bulkByID {
		req.replied.Store(true)
		req.cancel()
		delete(s.bulkByID, id)
	}
	if s.bulkSlicer != nil {
		s.bulkSlicer.Reset()
	}
	s.bulkMu.Unlock()
	for {
		select {
		case req := <-s.bulkQueue:
			req.replied.Store(true)
			req.cancel()
		default:
			select {
			case s.bulkResetCh <- struct{}{}:
			default:
			}
			return
		}
	}
}

func (s *RedirSession) cancelBulkReq(id uint64) {
	s.bulkMu.Lock()
	req, ok := s.bulkByID[id]
	if ok {
		delete(s.bulkByID, id)
		req.cancel()
	}
	s.bulkMu.Unlock()
	if ok {
		_ = s.finishBulkReq(req, statusCancelled, nil)
	}
}

func (s *RedirSession) waitForFrame(ctx context.Context, req *pendingBulkReq, lastSeq uint64, frameIdx uint8) (uint64, []byte) {
	waitCtx, cancel := context.WithCancel(ctx)
	if lastSeq == 0 && s.firstFrameTimeout > 0 {
		cancel()
		waitCtx, cancel = context.WithTimeout(ctx, s.firstFrameTimeout)
	}
	defer cancel()

	done := make(chan struct{})
	go func() {
		select {
		case <-req.cancelCh:
			cancel()
		case <-done:
		}
	}()
	defer close(done)
	return s.source.WaitNextFrame(waitCtx, lastSeq, frameIdx)
}

func (s *RedirSession) openBackoff(failCount int) time.Duration {
	if failCount <= 0 || len(s.openRetryDelays) == 0 {
		return 0
	}
	idx := failCount - 1
	if idx >= len(s.openRetryDelays) {
		idx = len(s.openRetryDelays) - 1
	}
	return s.openRetryDelays[idx]
}

func (s *RedirSession) runBulkWorker(ctx context.Context) {
	restoreThread := promoteCameraThread()
	defer restoreThread()

	sourceOpen, inFrame := false, false
	var openedFrameIdx uint8
	var lastSeq uint64
	var openFailCount int
	var nextOpenRetry time.Time
	lastSlicerGen := s.slicerGen.Load()

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	stopIdleTimer := func() {
		if idleTimer != nil {
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
		}
		idleCh = nil
	}
	resetIdleTimer := func() {
		stopIdleTimer()
		if idleTimer == nil {
			idleTimer = time.NewTimer(s.idleTimeout)
		} else {
			idleTimer.Reset(s.idleTimeout)
		}
		idleCh = idleTimer.C
	}
	closeSource := func() {
		stopIdleTimer()
		if !sourceOpen {
			return
		}
		s.source.Close()
		endHighResTimer()
		sourceOpen, inFrame, openedFrameIdx, lastSeq = false, false, 0, 0
		s.stats.Streaming.Store(false)
	}
	defer closeSource()

	for {
		var req *pendingBulkReq
		select {
		case <-ctx.Done():
			return
		case <-s.bulkResetCh:
			closeSource()
			continue
		case <-idleCh:
			if s.logf != nil {
				s.logf("webcam: bulk stream idle for %s; closing camera (LED off)", s.idleTimeout)
			}
			closeSource()
			continue
		case req = <-s.bulkQueue:
		}
		if req.cancelled.Load() {
			_ = s.finishBulkReq(req, statusCancelled, nil)
			inFrame = false
			continue
		}
		frameIdx := s.uvc.SelectedFrameIndex()
		if !sourceOpen || openedFrameIdx != frameIdx {
			if !sourceOpen && openFailCount > 0 && time.Now().Before(nextOpenRetry) {
				_ = s.finishBulkReq(req, statusStall, nil)
				continue
			}
			wasOpen := sourceOpen
			if !wasOpen {
				disableProcessPowerThrottling()
				beginHighResTimer()
			}
			if err := s.source.Open(ctx, frameIdx); err != nil {
				if wasOpen {
					closeSource()
				} else {
					endHighResTimer()
				}
				openFailCount++
				nextOpenRetry = time.Now().Add(s.openBackoff(openFailCount))
				if s.logf != nil {
					s.logf("webcam: open camera failed: %v", err)
				}
				_ = s.finishBulkReq(req, statusStall, nil)
				continue
			}
			openFailCount = 0
			nextOpenRetry = time.Time{}
			sourceOpen, openedFrameIdx, lastSeq, inFrame = true, frameIdx, 0, false
			lastSlicerGen = s.slicerGen.Load()
			s.stats.Streaming.Store(true)
			resetIdleTimer()
			if req.cancelled.Load() {
				_ = s.finishBulkReq(req, statusCancelled, nil)
				continue
			}
		} else {
			resetIdleTimer()
		}

		if curGen := s.slicerGen.Load(); curGen != lastSlicerGen {
			lastSlicerGen = curGen
			inFrame = false
		}
		if !inFrame {
			seq, jpg := s.waitForFrame(ctx, req, lastSeq, frameIdx)
			if req.cancelled.Load() {
				_ = s.finishBulkReq(req, statusCancelled, nil)
				continue
			}
			if len(jpg) == 0 && ctx.Err() == nil && lastSeq == 0 {
				jpg = darkPlaceholderJPEG(int(frameWidth(frameIdx)), int(frameHeight(frameIdx)))
			} else if len(jpg) == 0 {
				closeSource()
				_ = s.finishBulkReq(req, statusCancelled, nil)
				continue
			}
			if seq > lastSeq {
				lastSeq = seq
			}
			s.bulkMu.Lock()
			s.bulkSlicer.BeginFrameBytes(jpg)
			s.bulkMu.Unlock()
			inFrame = true
		}

		if req.cancelled.Load() {
			_ = s.finishBulkReq(req, statusCancelled, nil)
			inFrame = false
			continue
		}
		maxLen := int(req.length)
		if maxLen > int(bulkMaxXfr) {
			maxLen = int(bulkMaxXfr)
		}
		s.bulkMu.Lock()
		pkt, eof := s.bulkSlicer.NextPacketMax(maxLen)
		s.bulkMu.Unlock()

		if req.cancelled.Load() {
			_ = s.finishBulkReq(req, statusCancelled, nil)
			inFrame = false
			continue
		}
		if err := s.finishBulkReq(req, statusSuccess, pkt); err != nil {
			return
		}
		s.stats.PacketsSent.Add(1)
		s.stats.BytesSent.Add(uint64(len(pkt)))
		if eof {
			s.stats.FramesSent.Add(1)
			inFrame = false
		}
	}
}

func (s *RedirSession) readPacket(use64 bool) (uint32, uint64, []byte, error) {
	hdrLen := 12
	if use64 {
		hdrLen = 16
	}
	var hdr [16]byte
	if _, err := io.ReadFull(s.conn, hdr[:hdrLen]); err != nil {
		return 0, 0, nil, err
	}
	pktType := binary.LittleEndian.Uint32(hdr[0:4])
	length := binary.LittleEndian.Uint32(hdr[4:8])
	var id uint64
	if use64 {
		id = binary.LittleEndian.Uint64(hdr[8:16])
	} else {
		id = uint64(binary.LittleEndian.Uint32(hdr[8:12]))
	}
	if length > 16*1024*1024 {
		return 0, 0, nil, fmt.Errorf("packet too large: %d", length)
	}
	if length == 0 {
		return pktType, id, nil, nil
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(s.conn, payload); err != nil {
		return 0, 0, nil, err
	}
	return pktType, id, payload, nil
}

func (s *RedirSession) writePacket(pktType uint32, id uint64, payload []byte) error {
	return s.writePacketRaw(pktType, id, payload, s.use64BitIDs)
}

func (s *RedirSession) writePacketRaw(pktType uint32, id uint64, payload []byte, use64 bool) error {
	hdrLen := 12
	if use64 {
		hdrLen = 16
	}
	buf := make([]byte, hdrLen+len(payload))
	binary.LittleEndian.PutUint32(buf[0:4], pktType)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(payload)))
	if use64 {
		binary.LittleEndian.PutUint64(buf[8:16], id)
	} else {
		binary.LittleEndian.PutUint32(buf[8:12], uint32(id))
	}
	copy(buf[hdrLen:], payload)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for len(buf) > 0 {
		n, err := s.conn.Write(buf)
		if err != nil {
			return err
		}
		buf = buf[n:]
	}
	return nil
}
