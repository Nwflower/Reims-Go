package usbredir

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

type fakeTransport struct {
	vid    uint16
	pid    uint16
	mfg    string
	prod   string
	serial string

	inCh   chan []byte
	outMu  sync.Mutex
	writes [][]byte
	closed chan struct{}
	once   sync.Once
}

func newFakeTransport(vid, pid uint16) *fakeTransport {
	return &fakeTransport{
		vid:    vid,
		pid:    pid,
		mfg:    "Yubico",
		prod:   "YubiKey FIDO",
		serial: "12345678",
		inCh:   make(chan []byte, 4),
		closed: make(chan struct{}),
	}
}

func (f *fakeTransport) VendorID() uint16     { return f.vid }
func (f *fakeTransport) ProductID() uint16    { return f.pid }
func (f *fakeTransport) Manufacturer() string { return f.mfg }
func (f *fakeTransport) Product() string      { return f.prod }
func (f *fakeTransport) SerialNumber() string { return f.serial }

func (f *fakeTransport) ReadPacket(ctx context.Context, dst []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-f.closed:
		return 0, io.EOF
	case pkt := <-f.inCh:
		return copy(dst, pkt), nil
	}
}

func (f *fakeTransport) WritePacket(_ context.Context, packet []byte) error {
	cp := append([]byte(nil), packet...)
	f.outMu.Lock()
	f.writes = append(f.writes, cp)
	f.outMu.Unlock()
	return nil
}

func (f *fakeTransport) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func readFrame(t *testing.T, conn net.Conn, use64 bool) (uint32, uint64, []byte) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	hdrLen := 12
	if use64 {
		hdrLen = 16
	}
	hdr := make([]byte, hdrLen)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatalf("readFrame header: %v", err)
	}
	pktType := binary.LittleEndian.Uint32(hdr[0:4])
	length := binary.LittleEndian.Uint32(hdr[4:8])
	var id uint64
	if use64 {
		id = binary.LittleEndian.Uint64(hdr[8:16])
	} else {
		id = uint64(binary.LittleEndian.Uint32(hdr[8:12]))
	}
	body := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(conn, body); err != nil {
			t.Fatalf("readFrame body: %v", err)
		}
	}
	return pktType, id, body
}

func TestBridgeHandshakeDescriptorsAndCTAPHID(t *testing.T) {
	ft := newFakeTransport(0x1050, 0x0406)
	bridge, err := StartBridge(ft, nil)
	if err != nil {
		t.Fatalf("StartBridge: %v", err)
	}
	defer bridge.Close()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", bridge.Port()), 2*time.Second)
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer conn.Close()

	// 1. Server greeting (always 12-byte header)
	pktType, _, helloBody := readFrame(t, conn, false)
	if pktType != typeHello || len(helloBody) != 68 {
		t.Fatalf("unexpected hello: type=%d len=%d", pktType, len(helloBody))
	}

	// 2. Client hello advertising 64-bit IDs + bulk streams
	clientHello := make([]byte, 68)
	copy(clientHello, "qemu-test")
	binary.LittleEndian.PutUint32(clientHello[64:68], cap64BitIDs|capBulkStreams)
	if _, err := conn.Write(encodeFrame(typeHello, 0, clientHello, false)); err != nil {
		t.Fatalf("write hello: %v", err)
	}

	// Expect interface_info, ep_info (288B with bulk streams), device_connect (1050:0402)
	pktType, _, body := readFrame(t, conn, true)
	if pktType != typeInterfaceInfo || len(body) != 132 {
		t.Fatalf("expected interface_info(132), got type=%d len=%d", pktType, len(body))
	}
	pktType, _, body = readFrame(t, conn, true)
	if pktType != typeEpInfo || len(body) != 288 {
		t.Fatalf("expected ep_info(288), got type=%d len=%d", pktType, len(body))
	}
	pktType, _, body = readFrame(t, conn, true)
	if pktType != typeDeviceConnect || len(body) != 10 {
		t.Fatalf("expected device_connect(10), got type=%d len=%d", pktType, len(body))
	}
	if vid := binary.LittleEndian.Uint16(body[4:6]); vid != 0x1050 {
		t.Fatalf("connect vid=0x%04x, want 0x1050", vid)
	}
	if pid := binary.LittleEndian.Uint16(body[6:8]); pid != 0x0402 {
		t.Fatalf("connect pid=0x%04x, want 0x0402 (FIDO-only virtual PID)", pid)
	}

	// 3. Control GET_DESCRIPTOR (Device = 0x0100, Report = 0x2200)
	sendCtrl := func(id uint64, descVal, reqLen uint16) []byte {
		req := make([]byte, 10)
		req[0] = 0x80 // EP0 IN
		req[1] = 0x06 // GET_DESCRIPTOR
		req[2] = 0x80 // Device-to-Host
		binary.LittleEndian.PutUint16(req[4:6], descVal)
		binary.LittleEndian.PutUint16(req[8:10], reqLen)
		if _, err := conn.Write(encodeFrame(typeControlPacket, id, req, true)); err != nil {
			t.Fatalf("write ctrl: %v", err)
		}
		rt, rid, rbody := readFrame(t, conn, true)
		if rt != typeControlPacket || rid != id || len(rbody) < 10 || rbody[3] != statusSuccess {
			t.Fatalf("unexpected ctrl reply: type=%d id=%d len=%d", rt, rid, len(rbody))
		}
		return rbody[10:]
	}

	devDesc := sendCtrl(42, 0x0100, 18)
	if len(devDesc) != 18 || devDesc[1] != 0x01 {
		t.Fatalf("unexpected device descriptor len=%d", len(devDesc))
	}
	repDesc := sendCtrl(43, 0x2200, 64)
	if !bytes.Equal(repDesc, fidoHIDReportDescriptor) {
		t.Fatalf("report descriptor mismatch: got %d bytes", len(repDesc))
	}

	// 4. Start interrupt IN receiving and push a CTAPHID packet from the fake key
	if _, err := conn.Write(encodeFrame(typeStartInterruptReceiving, 99, []byte{0x81}, true)); err != nil {
		t.Fatalf("write start_interrupt: %v", err)
	}
	pktType, rid, body := readFrame(t, conn, true)
	if pktType != typeInterruptReceivingStat || rid != 99 || len(body) != 2 || body[0] != statusSuccess {
		t.Fatalf("unexpected interrupt_receiving_status: type=%d id=%d body=%x", pktType, rid, body)
	}

	inPkt := make([]byte, 64)
	copy(inPkt, []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x86, 0x00, 0x08})
	ft.inCh <- inPkt

	pktType, _, body = readFrame(t, conn, true)
	if pktType != typeInterruptPacket || len(body) != 68 || body[0] != 0x81 || !bytes.Equal(body[4:], inPkt) {
		t.Fatalf("unexpected interrupt IN packet: type=%d len=%d", pktType, len(body))
	}

	// 5. Send interrupt OUT CTAPHID packet from guest -> verify transport received it
	outReq := make([]byte, 4+64)
	outReq[0] = 0x01
	binary.LittleEndian.PutUint16(outReq[2:4], 64)
	copy(outReq[4:], []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x86, 0x00, 0x08, 0xAA})
	if _, err := conn.Write(encodeFrame(typeInterruptPacket, 100, outReq, true)); err != nil {
		t.Fatalf("write interrupt OUT: %v", err)
	}
	pktType, rid, body = readFrame(t, conn, true)
	if pktType != typeInterruptPacket || rid != 100 || len(body) != 4 || body[1] != statusSuccess {
		t.Fatalf("unexpected interrupt OUT ack: type=%d id=%d body=%x", pktType, rid, body)
	}

	ft.outMu.Lock()
	if len(ft.writes) != 1 || !bytes.Equal(ft.writes[0], outReq[4:]) {
		ft.outMu.Unlock()
		t.Fatalf("transport did not receive expected 64-byte CTAPHID packet: got %d writes", len(ft.writes))
	}
	ft.outMu.Unlock()

	// 6. Send EP0 SET_REPORT (bRequest=0x09, Host-to-Device) -> verify padded 64-byte write
	setReportPayload := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x81, 0x00, 0x01, 0x55}
	setReport := make([]byte, 10+len(setReportPayload))
	setReport[0] = 0x00 // EP0 OUT
	setReport[1] = 0x09 // SET_REPORT
	setReport[2] = 0x21 // Host-to-Device | Class | Interface
	binary.LittleEndian.PutUint16(setReport[4:6], 0x0200)
	binary.LittleEndian.PutUint16(setReport[8:10], uint16(len(setReportPayload)))
	copy(setReport[10:], setReportPayload)
	if _, err := conn.Write(encodeFrame(typeControlPacket, 101, setReport, true)); err != nil {
		t.Fatalf("write EP0 SET_REPORT: %v", err)
	}
	pktType, rid, body = readFrame(t, conn, true)
	if pktType != typeControlPacket || rid != 101 || len(body) < 10 || body[3] != statusSuccess {
		t.Fatalf("unexpected EP0 SET_REPORT reply: type=%d id=%d body=%x", pktType, rid, body)
	}

	wantEP0 := make([]byte, 64)
	copy(wantEP0, setReportPayload)
	ft.outMu.Lock()
	defer ft.outMu.Unlock()
	if len(ft.writes) != 2 || !bytes.Equal(ft.writes[1], wantEP0) {
		t.Fatalf("transport did not receive expected EP0 SET_REPORT 64-byte packet: got %d writes", len(ft.writes))
	}
}

func TestBridgeWithRealQEMU(t *testing.T) {
	qemuPath := os.Getenv("REIMS_QEMU_PATH")
	if qemuPath == "" {
		t.Skip("set REIMS_QEMU_PATH to run real QEMU usb-redir handshake test")
	}

	ft := newFakeTransport(0x1050, 0x0406)
	bridge, err := StartBridge(ft, func(format string, a ...any) { t.Logf(format, a...) })
	if err != nil {
		t.Fatalf("StartBridge: %v", err)
	}
	defer bridge.Close()

	qmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc qmp port: %v", err)
	}
	qmpPort := qmpLn.Addr().(*net.TCPAddr).Port
	_ = qmpLn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, qemuPath,
		"-machine", "q35",
		"-display", "none",
		"-device", "qemu-xhci,id=xhci",
		"-qmp", fmt.Sprintf("tcp:127.0.0.1:%d,server=on,wait=off", qmpPort),
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start qemu: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	var conn *qmp.Conn
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err = qmp.Dial(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", qmpPort))
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial qemu QMP: %v (stderr: %s)", err, stderr.String())
	}
	defer conn.Close()

	ok, err := conn.SupportsUSBRedir()
	if err != nil || !ok {
		t.Fatalf("SupportsUSBRedir() = %v, %v", ok, err)
	}
	if err := conn.AttachUSBRedir("ch_test", "dev_test", bridge.Port()); err != nil {
		t.Fatalf("AttachUSBRedir: %v", err)
	}

	waitDeadline := time.Now().Add(5 * time.Second)
	for !bridge.Connected() && time.Now().Before(waitDeadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !bridge.Connected() {
		t.Fatalf("QEMU did not connect to usbredir bridge on port %d (stderr: %s)", bridge.Port(), stderr.String())
	}

	if err := conn.DetachUSBRedir("ch_test", "dev_test"); err != nil {
		t.Fatalf("DetachUSBRedir: %v", err)
	}
}
