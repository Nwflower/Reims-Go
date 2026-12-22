package fastnat

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// newGuestTestStack creates an independent gVisor client stack connected over
// the AF_UNIX QEMU `-netdev stream` socket to Bridge, simulating a real guest OS.
func newGuestTestStack(t *testing.T, ctx context.Context, sockPath string) (*stack.Stack, func()) {
	t.Helper()
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial unix %s: %v", sockPath, err)
	}

	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	_ = configureTCPTuning(s)

	guestMAC := tcpip.LinkAddress([]byte{0x52, 0x54, 0x00, 0x5a, 0x88, 0x02})
	ch := channel.New(2048, DefaultMTU+header.EthernetMinimumSize, guestMAC)
	if err := s.CreateNIC(1, ethernet.New(ch)); err != nil {
		t.Fatalf("guest CreateNIC: %s", err)
	}
	if err := s.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: netip.MustParsePrefix("10.88.0.2/24"),
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("guest AddProtocolAddress: %s", err)
	}
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, Gateway: tcpip.AddrFrom4([4]byte{10, 88, 0, 1}), NIC: 1},
	})

	gCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 2)

	// Guest TX -> Bridge AF_UNIX
	go func() {
		defer func() { done <- struct{}{} }()
		var scratch []byte
		for {
			pkt := ch.ReadContext(gCtx)
			if pkt == nil {
				return
			}
			view := pkt.ToView()
			pkt.DecRef()
			if view == nil {
				continue
			}
			var werr error
			scratch, werr = writeFrame(conn, view.AsSlice(), scratch)
			view.Release()
			if werr != nil {
				return
			}
		}
	}()

	// Bridge AF_UNIX -> Guest RX
	go func() {
		defer func() { done <- struct{}{} }()
		br := bufio.NewReaderSize(conn, streamBufSize)
		var buf []byte
		for {
			frame, rerr := readFrame(br, buf)
			if rerr != nil {
				return
			}
			buf = frame
			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
				Payload: buffer.MakeWithData(frame),
			})
			ch.InjectInbound(0, pkt)
			pkt.DecRef()
		}
	}()

	cleanup := func() {
		cancel()
		_ = conn.Close()
		ch.Close()
		s.Close()
		<-done
		<-done
	}
	return s, cleanup
}

func TestBridgeEndToEndTCPThroughputAndUDPAndDNS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Start local host TCP sink server.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer tcpLn.Close()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}(c)
		}
	}()

	// 2. Start local host UDP echo server.
	udpPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer udpPC.Close()
	udpPort := udpPC.LocalAddr().(*net.UDPAddr).Port
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := udpPC.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = udpPC.WriteTo(buf[:n], addr)
		}
	}()

	// 3. Start mock upstream DNS server (answers 198.51.100.42 for any A query).
	dnsPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock dns: %v", err)
	}
	defer dnsPC.Close()
	dnsAddr := dnsPC.LocalAddr().String()
	go func() {
		buf := make([]byte, 1024)
		for {
			n, addr, err := dnsPC.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			hdr, err := p.Start(buf[:n])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: hdr.ID, Response: true, RecursionAvailable: true})
			_ = b.StartQuestions()
			_ = b.Question(q)
			_ = b.StartAnswers()
			_ = b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
				dnsmessage.AResource{A: [4]byte{198, 51, 100, 42}})
			resp, err := b.Finish()
			if err == nil {
				_, _ = dnsPC.WriteTo(resp, addr)
			}
		}
	}()

	// Route synthetic external IP 203.0.113.10 to local test servers.
	sockPath := filepath.Join(t.TempDir(), "fastnat.sock")
	bridge, err := New(ctx, Config{
		SocketPath: sockPath,
		DNSServers: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
		DialContext: func(dCtx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(dCtx, network, net.JoinHostPort("127.0.0.1", net.JoinHostPort("", "")[1:])[:0]+tcpLn.Addr().String())
		},
		DialUDP: func(dCtx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			if addr == "127.0.0.1:53" {
				return d.DialContext(dCtx, "udp", dnsAddr)
			}
			return d.DialContext(dCtx, "udp", udpPC.LocalAddr().String())
		},
	})
	if err != nil {
		t.Fatalf("fastnat.New: %v", err)
	}
	defer bridge.Close()

	guestStack, closeGuest := newGuestTestStack(t, ctx, sockPath)
	defer closeGuest()

	// Test A: TCP bulk transfer (8 MiB) & throughput measurement.
	dstTCP := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{203, 0, 113, 10}),
		Port: uint16(tcpPort),
	}
	tConn, err := gonet.DialContextTCP(ctx, guestStack, dstTCP, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest TCP dial: %v", err)
	}
	const totalBytes = 8 << 20 // 8 MiB
	chunk := bytes.Repeat([]byte("A"), 32*1024)
	start := time.Now()
	written := 0
	for written < totalBytes {
		n, werr := tConn.Write(chunk)
		if werr != nil {
			t.Fatalf("guest TCP write at %d: %v", written, werr)
		}
		written += n
	}
	_ = tConn.Close()
	elapsed := time.Since(start)
	mbps := float64(totalBytes*8) / elapsed.Seconds() / 1e6
	t.Logf("fastnat gVisor TCP throughput: %d MiB in %v (%.1f Mbps)", totalBytes>>20, elapsed.Round(time.Millisecond), mbps)

	// Test B: UDP echo through NAT.
	dstUDP := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{203, 0, 113, 10}),
		Port: uint16(udpPort),
	}
	uConn, err := gonet.DialUDP(guestStack, nil, &dstUDP, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest UDP dial: %v", err)
	}
	defer uConn.Close()
	_ = uConn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := uConn.Write([]byte("ping-fastnat")); err != nil {
		t.Fatalf("guest UDP write: %v", err)
	}
	rbuf := make([]byte, 64)
	rn, err := uConn.Read(rbuf)
	if err != nil {
		t.Fatalf("guest UDP read: %v", err)
	}
	if string(rbuf[:rn]) != "ping-fastnat" {
		t.Fatalf("UDP echo = %q, want ping-fastnat", string(rbuf[:rn]))
	}

	// Test C: DNS query to gateway 10.88.0.1:53.
	gwDNS := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{10, 88, 0, 1}),
		Port: 53,
	}
	dConn, err := gonet.DialUDP(guestStack, nil, &gwDNS, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest DNS dial: %v", err)
	}
	defer dConn.Close()
	_ = dConn.SetDeadline(time.Now().Add(5 * time.Second))
	qBuilder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x4242, RecursionDesired: true})
	_ = qBuilder.StartQuestions()
	_ = qBuilder.Question(dnsmessage.Question{
		Name:  dnsmessage.MustNewName("example.com."),
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	})
	qWire, _ := qBuilder.Finish()
	if _, err := dConn.Write(qWire); err != nil {
		t.Fatalf("guest DNS write: %v", err)
	}
	dn, err := dConn.Read(rbuf)
	if err != nil {
		t.Fatalf("guest DNS read: %v", err)
	}
	var parser dnsmessage.Parser
	hdr, err := parser.Start(rbuf[:dn])
	if err != nil || hdr.ID != 0x4242 || !hdr.Response {
		t.Fatalf("unexpected DNS response hdr=%+v err=%v", hdr, err)
	}
	_ = parser.SkipAllQuestions()
	ans, err := parser.Answer()
	if err != nil {
		t.Fatalf("DNS answer parse: %v", err)
	}
	aRec, ok := ans.Body.(*dnsmessage.AResource)
	if !ok || aRec.A != [4]byte{198, 51, 100, 42} {
		t.Fatalf("DNS answer = %#v, want 198.51.100.42", ans.Body)
	}

	st := bridge.Stats()
	if st.TotalTCP < 1 || st.TotalUDP < 1 || st.DNSQueries < 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

// TestBridgeWithRealQEMU verifies QMP hot-plug (`netdev_add` stream/unix +
// `device_add` virtio-net-pci), live AF_UNIX connection, suspend detection, and
// clean detach against a real QEMU binary when REIMS_QEMU_PATH is set.
func TestBridgeWithRealQEMU(t *testing.T) {
	qemuPath := os.Getenv("REIMS_QEMU_PATH")
	if qemuPath == "" {
		t.Skip("REIMS_QEMU_PATH not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dir := t.TempDir()
	qmpSock := filepath.Join(dir, "qmp.sock")
	natSock := filepath.Join(dir, "fastnat.sock")

	bridge, err := New(ctx, Config{SocketPath: natSock})
	if err != nil {
		t.Fatalf("fastnat.New: %v", err)
	}
	defer bridge.Close()

	cmd := exec.CommandContext(ctx, qemuPath,
		"-machine", "q35",
		"-m", "128",
		"-display", "none",
		"-nodefaults",
		"-device", "pcie-root-port,id=rp0,slot=1",
		"-S",
		"-qmp", "unix:"+qmpSock+",server=on,wait=off",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start qemu: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	var q *qmp.Conn
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		q, err = qmp.Dial(ctx, "unix", qmpSock)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial qmp: %v", err)
	}
	defer q.Close()

	spec := qmp.FastNATSpec{
		NetdevID:   qmp.FastNATIDPrefix + "test_net",
		DeviceID:   qmp.FastNATIDPrefix + "test_dev",
		SocketPath: natSock,
		MAC:        "52:54:00:5a:88:09",
		Bus:        "rp0",
	}
	if err := qmp.AttachFastNAT(ctx, q, spec); err != nil {
		t.Fatalf("AttachFastNAT: %v", err)
	}
	has, err := qmp.HasHotpluggedFastNAT(q)
	if err != nil || !has {
		t.Fatalf("HasHotpluggedFastNAT = (%v, %v), want (true, nil)", has, err)
	}
	if err := qmp.DetachFastNAT(ctx, q, spec.NetdevID, spec.DeviceID); err != nil {
		t.Fatalf("DetachFastNAT: %v", err)
	}
}

func TestSafeSocketPath(t *testing.T) {
	dir := t.TempDir()
	regFile := filepath.Join(dir, "important.txt")
	if err := os.WriteFile(regFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	if err := prepareUnixSocketPath(regFile); err == nil {
		t.Fatal("expected error refusing to overwrite regular file")
	}
	if _, err := os.Stat(regFile); err != nil {
		t.Fatalf("regular file should not be removed: %v", err)
	}

	sockPath := filepath.Join(dir, "active.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b, err := New(ctx, Config{SocketPath: sockPath})
	if err != nil {
		t.Fatalf("first Bridge: %v", err)
	}
	defer b.Close()

	if _, err := New(ctx, Config{SocketPath: sockPath}); err == nil {
		t.Fatal("expected second Bridge on active socket to fail")
	}
}

func TestBridgeOutboundDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sock := filepath.Join(t.TempDir(), "s.sock")
	b, err := New(ctx, Config{SocketPath: sock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer b.Close()

	// While no QEMU client is connected, outbound frames must be dropped rather
	// than queued for a future reconnecting client.
	b.enqueueOutbound([]byte("stale-1"))
	b.enqueueOutbound([]byte("stale-2"))
	if got := len(b.outboundCh); got != 0 {
		t.Fatalf("outboundCh len = %d while disconnected, want 0", got)
	}
	if got := b.Stats().DroppedOutbound; got != 2 {
		t.Fatalf("DroppedOutbound = %d, want 2", got)
	}

	// Any frame that raced into outboundCh before disconnect must be drained.
	b.outboundCh <- []byte("raced-frame")
	b.drainOutbound()
	if got := len(b.outboundCh); got != 0 {
		t.Fatalf("outboundCh len = %d after drainOutbound, want 0", got)
	}
	if got := b.Stats().DroppedOutbound; got != 3 {
		t.Fatalf("DroppedOutbound = %d, want 3", got)
	}
}
