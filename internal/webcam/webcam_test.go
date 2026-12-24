package webcam

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecordReadSaveAtomic(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(nil)

	// Missing record defaults to Enabled=false.
	rec, err := mgr.ReadRecord(dir)
	if err != nil {
		t.Fatalf("ReadRecord missing: %v", err)
	}
	if rec.Version != 1 || rec.Enabled || rec.DeviceID != "" {
		t.Fatalf("unexpected default record: %+v", rec)
	}

	// Save & reload roundtrip.
	want := Record{Enabled: true, DeviceID: `\\?\usb#vid_1234#cam`}
	if err := mgr.SaveRecord(dir, want); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}
	got, err := mgr.ReadRecord(dir)
	if err != nil {
		t.Fatalf("ReadRecord reload: %v", err)
	}
	if got.Version != 1 || !got.Enabled || got.DeviceID != want.DeviceID {
		t.Fatalf("got %+v, want version=1 enabled=true device=%q", got, want.DeviceID)
	}

	// Corrupt JSON returns an error without clobbering the file.
	path := filepath.Join(dir, RecordFile)
	corrupt := []byte("{bad-json")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if _, err := mgr.ReadRecord(dir); err == nil {
		t.Fatal("expected error for corrupt record")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, corrupt) {
		t.Fatalf("corrupt file was modified: %q", string(after))
	}
}

func TestUVCDescriptorsAndProbeCommit(t *testing.T) {
	dev := NewUVCDevice(nil)
	desc, status := dev.HandleControl(ControlRequest{
		RequestType: 0x80,
		Request:     usbReqGetDescriptor,
		Value:       uint16(descDevice) << 8,
		Length:      18,
	})
	if status != statusSuccess || len(desc) != 18 {
		t.Fatalf("GET_DESCRIPTOR(device): status=%d len=%d", status, len(desc))
	}
	if binary.LittleEndian.Uint16(desc[8:10]) != cameraVID || binary.LittleEndian.Uint16(desc[10:12]) != cameraPID {
		t.Fatalf("unexpected VID:PID %04x:%04x", binary.LittleEndian.Uint16(desc[8:10]), binary.LittleEndian.Uint16(desc[10:12]))
	}

	cfg, status := dev.HandleControl(ControlRequest{
		RequestType: 0x80,
		Request:     usbReqGetDescriptor,
		Value:       uint16(descConfiguration) << 8,
		Length:      512,
	})
	if status != statusSuccess || len(cfg) < 60 || int(binary.LittleEndian.Uint16(cfg[2:4])) != len(cfg) {
		t.Fatalf("invalid config descriptor: status=%d len=%d", status, len(cfg))
	}

	// Probe/Commit frame 2 (640x480).
	data := make([]byte, 34)
	data[2] = 1
	data[3] = 2
	_, status = dev.HandleControl(ControlRequest{
		RequestType: 0x21,
		Request:     uvcSetCur,
		Value:       uint16(vsCommitControl) << 8,
		Index:       1,
		Length:      34,
		Data:        data,
	})
	if status != statusSuccess || dev.SelectedFrameIndex() != 2 {
		t.Fatalf("VS_COMMIT failed: status=%d frame=%d", status, dev.SelectedFrameIndex())
	}
}

func TestFrameSlicer(t *testing.T) {
	slicer := NewFrameSlicer(100)
	frame := bytes.Repeat([]byte{0xAA}, 210)
	slicer.BeginFrameBytes(frame)

	var combined []byte
	var eof bool
	var fid0 byte
	pkts := 0
	for !eof {
		var pkt []byte
		pkt, eof = slicer.NextPacketMax(100)
		if len(pkt) <= uvcHeaderLen || pkt[0] != uvcHeaderLen {
			t.Fatalf("invalid packet header len=%d bHeaderLength=%d", len(pkt), pkt[0])
		}
		if pkts == 0 {
			fid0 = pkt[1] & 1
		}
		if eof && (pkt[1]&0x02) == 0 {
			t.Fatal("expected EOF bit on final packet")
		}
		combined = append(combined, pkt[uvcHeaderLen:]...)
		pkts++
	}
	if pkts != 3 || !bytes.Equal(combined, frame) {
		t.Fatalf("reassembled mismatch: pkts=%d len=%d", pkts, len(combined))
	}

	// Next frame must toggle FID.
	slicer.BeginFrameBytes([]byte{0xFF, 0xD8, 0xFF, 0xD9})
	pkt2, eof2 := slicer.NextPacketMax(100)
	if !eof2 || (pkt2[1]&1) == fid0 {
		t.Fatalf("expected FID toggle and EOF: fid0=%d hdr=0x%02x eof=%v", fid0, pkt2[1], eof2)
	}
}

type mockFrameSource struct {
	mu               sync.Mutex
	openCount        int
	closeCount       int
	openedFrameIdxs  []uint8
	lastOpenCtx      context.Context
	openDelay        time.Duration
	resetSeqOnOpen   bool
	strictSeq        bool
	emptyUntilReopen bool
	delayFirst       time.Duration
	blockAlways      bool
	seq              atomic.Uint64
	frame            []byte
	openErr          error
}

func (m *mockFrameSource) Open(ctx context.Context, frameIdx uint8) error {
	m.mu.Lock()
	if m.openErr != nil {
		err := m.openErr
		m.mu.Unlock()
		return err
	}
	m.openCount++
	m.openedFrameIdxs = append(m.openedFrameIdxs, frameIdx)
	m.lastOpenCtx = ctx
	m.emptyUntilReopen = false
	if m.resetSeqOnOpen {
		m.seq.Store(0)
	}
	delay := m.openDelay
	m.mu.Unlock()
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (m *mockFrameSource) WaitNextFrame(ctx context.Context, lastSeq uint64, _ uint8) (uint64, []byte) {
	m.mu.Lock()
	delay := m.delayFirst
	blockAlways := m.blockAlways
	emptyUntilReopen := m.emptyUntilReopen
	strictSeq := m.strictSeq
	frame := m.frame
	m.mu.Unlock()
	if emptyUntilReopen {
		return lastSeq, nil
	}
	if blockAlways {
		<-ctx.Done()
		return lastSeq, nil
	}
	if lastSeq == 0 && delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return lastSeq, nil
		case <-t.C:
		}
	}
	next := m.seq.Add(1)
	if strictSeq && next <= lastSeq {
		return lastSeq, nil
	}
	return next, frame
}

func (m *mockFrameSource) Close() {
	m.mu.Lock()
	m.closeCount++
	m.mu.Unlock()
}

func (m *mockFrameSource) counts() (opens, closes int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.openCount, m.closeCount
}

func tinyTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetRGBA(x, y, color.RGBA{200, 100, 50, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 70}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func writeTestPacket(t *testing.T, w io.Writer, pktType uint32, id uint64, payload []byte, use64 bool) {
	t.Helper()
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
	if _, err := w.Write(buf); err != nil {
		t.Fatalf("write packet %d: %v", pktType, err)
	}
}

func readTestPacket(t *testing.T, r io.Reader, use64 bool) (uint32, uint64, []byte) {
	t.Helper()
	hdrLen := 12
	if use64 {
		hdrLen = 16
	}
	var hdr [16]byte
	if _, err := io.ReadFull(r, hdr[:hdrLen]); err != nil {
		t.Fatalf("read packet header: %v", err)
	}
	pktType := binary.LittleEndian.Uint32(hdr[0:4])
	length := binary.LittleEndian.Uint32(hdr[4:8])
	var id uint64
	if use64 {
		id = binary.LittleEndian.Uint64(hdr[8:16])
	} else {
		id = uint64(binary.LittleEndian.Uint32(hdr[8:12]))
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			t.Fatalf("read packet payload: %v", err)
		}
	}
	return pktType, id, payload
}

func performTestHandshake(t *testing.T, client net.Conn) {
	t.Helper()
	// Read server hello (12-byte header).
	pktType, _, _ := readTestPacket(t, client, false)
	if pktType != pktHello {
		t.Fatalf("expected server hello, got %d", pktType)
	}
	// Reply with peer hello supporting all capabilities.
	var hello [68]byte
	copy(hello[:64], "qemu-test")
	binary.LittleEndian.PutUint32(hello[64:68], ourCaps)
	writeTestPacket(t, client, pktHello, 0, hello[:], false)

	// Drain interface_info, ep_info, device_connect (64-bit IDs).
	for _, want := range []uint32{pktInterfaceInfo, pktEpInfo, pktDeviceConnect} {
		got, _, _ := readTestPacket(t, client, true)
		if got != want {
			t.Fatalf("expected packet %d, got %d", want, got)
		}
	}
}

func sendBulkIn(t *testing.T, client net.Conn, id uint64, length uint32) {
	t.Helper()
	var req [10]byte
	req[0] = bulkEPAddr
	binary.LittleEndian.PutUint16(req[2:4], uint16(length))
	binary.LittleEndian.PutUint16(req[8:10], uint16(length>>16))
	writeTestPacket(t, client, pktBulkPacket, id, req[:], true)
}

func TestBulkIdleTimeoutAndCleanReopen(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	realJPG := tinyTestJPEG(t)
	src := &mockFrameSource{frame: realJPG}
	stats := &SessionStats{}
	sess := NewRedirSession(server, src, stats, nil)
	sess.idleTimeout = 80 * time.Millisecond
	sess.firstFrameTimeout = 80 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Run(ctx) }()

	performTestHandshake(t, client)

	// 1. First Bulk IN opens the camera and delivers the MJPEG frame.
	sendBulkIn(t, client, 1, 16384)
	pktType, id, payload := readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 1 || payload[1] != statusSuccess {
		t.Fatalf("unexpected bulk reply 1: type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if !bytes.Equal(payload[10+uvcHeaderLen:], realJPG) {
		t.Fatal("first bulk reply did not carry expected JPEG frame")
	}
	opens, _ := src.counts()
	if opens != 1 {
		t.Fatalf("expected 1 open, got %d", opens)
	}

	// 2. Wait past idle timeout -> camera closes cleanly (LED off).
	time.Sleep(150 * time.Millisecond)
	_, closes := src.counts()
	if closes < 1 || stats.Streaming.Load() {
		t.Fatalf("expected idle close: closes=%d streaming=%v", closes, stats.Streaming.Load())
	}

	// 3. Reopen cleanly on next Bulk IN without stall/error.
	sendBulkIn(t, client, 2, 16384)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 2 || payload[1] != statusSuccess {
		t.Fatalf("unexpected bulk reply 2 after reopen: type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if !bytes.Equal(payload[10+uvcHeaderLen:], realJPG) {
		t.Fatal("reopened bulk reply did not carry expected JPEG frame")
	}
	opens, _ = src.counts()
	if opens != 2 {
		t.Fatalf("expected 2 opens after reopen, got %d", opens)
	}

	cancel()
	<-done
}

func TestBulkColdFirstFrameFallbackAndCancel(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	realJPG := tinyTestJPEG(t)
	src := &mockFrameSource{frame: realJPG, delayFirst: 250 * time.Millisecond}
	sess := NewRedirSession(server, src, nil, nil)
	sess.idleTimeout = 2 * time.Second
	sess.firstFrameTimeout = 60 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Run(ctx) }()

	performTestHandshake(t, client)

	// Slow cold open returns dark placeholder JPEG instead of stalling.
	start := time.Now()
	sendBulkIn(t, client, 10, 16384)
	pktType, id, payload := readTestPacket(t, client, true)
	elapsed := time.Since(start)
	if pktType != pktBulkPacket || id != 10 || payload[1] != statusSuccess {
		t.Fatalf("expected fallback success, got type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if elapsed > 220*time.Millisecond {
		t.Fatalf("fallback took too long: %s", elapsed)
	}
	data := payload[10+uvcHeaderLen:]
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatalf("fallback payload is not valid JPEG (len=%d)", len(data))
	}

	// Cancel request while worker is blocked forever -> must reply statusCancelled.
	src.mu.Lock()
	src.blockAlways = true
	src.mu.Unlock()
	sendBulkIn(t, client, 11, 16384)
	time.Sleep(25 * time.Millisecond)
	writeTestPacket(t, client, pktCancelDataPacket, 11, nil, true)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 11 || payload[1] != statusCancelled {
		t.Fatalf("expected cancelled bulk reply for id=11, got type=%d id=%d status=%d", pktType, id, payload[1])
	}

	src.mu.Lock()
	src.blockAlways = false
	src.delayFirst = 0
	src.mu.Unlock()
	sendBulkIn(t, client, 12, 16384)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 12 || payload[1] != statusSuccess {
		t.Fatalf("expected recovery after cancel, got type=%d id=%d status=%d", pktType, id, payload[1])
	}

	cancel()
	<-done
}

func sendVSCommit(t *testing.T, client net.Conn, id uint64, frameIdx uint8) {
	t.Helper()
	var buf [10 + 26]byte
	buf[0] = 0x00 // ep 0 OUT
	buf[1] = 0x01 // SET_CUR
	buf[2] = 0x21 // class, interface, host-to-device
	binary.LittleEndian.PutUint16(buf[4:6], 0x0200) // VS_COMMIT_CONTROL
	binary.LittleEndian.PutUint16(buf[6:8], 0x0001) // interface 1
	binary.LittleEndian.PutUint16(buf[8:10], 26)
	buf[10+2] = 1 // bFormatIndex
	buf[10+3] = frameIdx
	writeTestPacket(t, client, pktControlPacket, id, buf[:], true)
	pktType, gotID, payload := readTestPacket(t, client, true)
	if pktType != pktControlPacket || gotID != id || len(payload) < 4 || payload[3] != statusSuccess {
		t.Fatalf("unexpected VS_COMMIT reply: type=%d id=%d status=%v", pktType, gotID, payload)
	}
}

func TestBulkResolutionSwitchReopenAndCancel(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	realJPG := tinyTestJPEG(t)
	src := &mockFrameSource{frame: realJPG, resetSeqOnOpen: true, strictSeq: true}
	sess := NewRedirSession(server, src, nil, nil)
	sess.idleTimeout = 2 * time.Second
	sess.firstFrameTimeout = 80 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Run(ctx) }()

	performTestHandshake(t, client)

	// 1. Stream 5 frames at frameIdx=2 (640x480).
	sendVSCommit(t, client, 100, 2)
	for i := uint64(1); i <= 5; i++ {
		sendBulkIn(t, client, i, 16384)
		pktType, id, payload := readTestPacket(t, client, true)
		if pktType != pktBulkPacket || id != i || payload[1] != statusSuccess {
			t.Fatalf("frameIdx=2 bulk reply %d failed: type=%d id=%d status=%d", i, pktType, id, payload[1])
		}
	}
	src.mu.Lock()
	gotIdxs := append([]uint8(nil), src.openedFrameIdxs...)
	src.mu.Unlock()
	if !bytes.Equal(gotIdxs, []uint8{2}) {
		t.Fatalf("expected openedFrameIdxs=[2], got %v", gotIdxs)
	}

	// 2. Switch to frameIdx=1 (1280x720) with slow open and cancel the triggering Bulk IN.
	src.mu.Lock()
	src.openDelay = 40 * time.Millisecond
	src.mu.Unlock()
	sendVSCommit(t, client, 101, 1)

	sendBulkIn(t, client, 6, 16384)
	time.Sleep(15 * time.Millisecond)
	writeTestPacket(t, client, pktCancelDataPacket, 6, nil, true)
	pktType, id, payload := readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 6 || payload[1] != statusCancelled {
		t.Fatalf("expected cancelled bulk reply for id=6, got type=%d id=%d status=%d", pktType, id, payload[1])
	}

	// Wait briefly for the session-scoped Open(ctx, 1) to complete.
	time.Sleep(50 * time.Millisecond)
	src.mu.Lock()
	openCtxErr := src.lastOpenCtx.Err()
	gotIdxs = append([]uint8(nil), src.openedFrameIdxs...)
	src.openDelay = 0
	src.mu.Unlock()
	if openCtxErr != nil {
		t.Fatalf("expected Open ctx to stay alive after URB cancel, got %v", openCtxErr)
	}
	if !bytes.Equal(gotIdxs, []uint8{2, 1}) {
		t.Fatalf("expected openedFrameIdxs=[2 1], got %v", gotIdxs)
	}

	// 3. Next Bulk IN must immediately deliver frame seq=1 (lastSeq was reset to 0).
	sendBulkIn(t, client, 7, 16384)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 7 || payload[1] != statusSuccess {
		t.Fatalf("expected success after resolution switch, got type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if !bytes.Equal(payload[10+uvcHeaderLen:], realJPG) {
		t.Fatal("resolution-switched bulk reply did not carry expected JPEG frame")
	}

	// 4. Unexpected stream EOF must self-heal by closing source instead of looping statusCancelled.
	src.mu.Lock()
	src.emptyUntilReopen = true
	src.mu.Unlock()
	sendBulkIn(t, client, 8, 16384)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 8 || payload[1] != statusCancelled {
		t.Fatalf("expected statusCancelled on unexpected EOF, got type=%d id=%d status=%d", pktType, id, payload[1])
	}
	_, closes := src.counts()
	if closes < 1 {
		t.Fatalf("expected self-heal Close() on unexpected EOF, got closes=%d", closes)
	}

	// 5. Subsequent Bulk IN cleanly reopens the camera and succeeds.
	sendBulkIn(t, client, 9, 16384)
	pktType, id, payload = readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 9 || payload[1] != statusSuccess {
		t.Fatalf("expected clean reopen after EOF, got type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if !bytes.Equal(payload[10+uvcHeaderLen:], realJPG) {
		t.Fatal("reopened bulk reply after EOF did not carry expected JPEG frame")
	}
	src.mu.Lock()
	gotIdxs = append([]uint8(nil), src.openedFrameIdxs...)
	src.mu.Unlock()
	if len(gotIdxs) != 3 || gotIdxs[2] != 1 {
		t.Fatalf("expected 3 opens ending with frameIdx=1, got %v", gotIdxs)
	}

	cancel()
	<-done
}

func TestManagerSingleAcceptClosesListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	bCtx, bCancel := context.WithCancel(context.Background())
	defer bCancel()

	mgr := NewManager(nil)
	b := &vmBridge{
		vmKey:    "vm-single",
		listener: ln,
		cancel:   bCancel,
		done:     make(chan struct{}),
		stats:    &SessionStats{},
	}
	go mgr.serveBridge(bCtx, b)

	first, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("first dial failed: %v", err)
	}
	defer first.Close()

	// Wait for the server hello so we know Accept returned and Close ran.
	pktType, _, _ := readTestPacket(t, first, false)
	if pktType != pktHello {
		t.Fatalf("expected server hello, got %d", pktType)
	}

	// Second connection must be rejected because the listener is closed.
	second, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err == nil {
		_ = second.Close()
		t.Fatal("expected second connection to be rejected after single accept")
	}

	bCancel()
	_ = first.Close()
	select {
	case <-b.done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveBridge did not exit after cancel")
	}
}

func TestManagerStopLocalInvalidatesStaleAttachGeneration(t *testing.T) {
	mgr := NewManager(nil)
	gen := mgr.Generation("vm1")
	mgr.StopLocal("vm1")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := mgr.AttachIfGeneration(ctx, "vm1", t.TempDir(), "", gen); err != nil {
		t.Fatalf("AttachIfGeneration with stale gen should no-op, got %v", err)
	}
	if st := mgr.Status("vm1"); st.Attached {
		t.Fatalf("stale AttachIfGeneration should not leave bridge attached: %+v", st)
	}
}

func TestBulkOpenFailureBackoff(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	realJPG := tinyTestJPEG(t)
	src := &mockFrameSource{frame: realJPG, openErr: errors.New("camera access denied")}
	var openCalls atomic.Int32
	sess := NewRedirSession(server, &countingErrorSource{inner: src, calls: &openCalls}, nil, nil)
	sess.openRetryDelays = []time.Duration{40 * time.Millisecond, 80 * time.Millisecond, 120 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Run(ctx) }()

	performTestHandshake(t, client)

	for i := uint64(1); i <= 3; i++ {
		sendBulkIn(t, client, i, 16384)
		pktType, id, payload := readTestPacket(t, client, true)
		if pktType != pktBulkPacket || id != i || payload[1] != statusStall {
			t.Fatalf("expected statusStall for id=%d, got type=%d id=%d status=%d", i, pktType, id, payload[1])
		}
	}
	if got := openCalls.Load(); got != 1 {
		t.Fatalf("expected 1 Open call during backoff window, got %d", got)
	}

	time.Sleep(55 * time.Millisecond)
	src.mu.Lock()
	src.openErr = nil
	src.mu.Unlock()

	sendBulkIn(t, client, 4, 16384)
	pktType, id, payload := readTestPacket(t, client, true)
	if pktType != pktBulkPacket || id != 4 || payload[1] != statusSuccess {
		t.Fatalf("expected recovery after backoff, got type=%d id=%d status=%d", pktType, id, payload[1])
	}
	if got := openCalls.Load(); got != 2 {
		t.Fatalf("expected 2 Open calls after backoff elapsed, got %d", got)
	}

	cancel()
	<-done
}

type countingErrorSource struct {
	inner FrameSource
	calls *atomic.Int32
}

func (c *countingErrorSource) Open(ctx context.Context, frameIdx uint8) error {
	c.calls.Add(1)
	return c.inner.Open(ctx, frameIdx)
}

func (c *countingErrorSource) WaitNextFrame(ctx context.Context, lastSeq uint64, frameIdx uint8) (uint64, []byte) {
	return c.inner.WaitNextFrame(ctx, lastSeq, frameIdx)
}

func (c *countingErrorSource) Close() { c.inner.Close() }
