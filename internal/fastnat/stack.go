package fastnat

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	nicID          tcpip.NICID = 1
	channelDepth               = 2048
	copyBufferSize             = 64 * 1024
)

var copyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, copyBufferSize)
		return &buf
	},
}

// Stats holds lock-free operational counters for a Bridge.
type Stats struct {
	RxFrames        uint64
	TxFrames        uint64
	ActiveTCP       int64
	TotalTCP        uint64
	ActiveUDP       int64
	TotalUDP        uint64
	DNSQueries      uint64
	DHCPReplies     uint64
	DroppedOutbound uint64
}

type natStack struct {
	cfg     Config
	stack   *stack.Stack
	ch      *channel.Endpoint
	dhcp    *dhcpServer
	dns     *dnsProxy
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	tcpSem  chan struct{}
	udpSem  chan struct{}
	dnsSem  chan struct{}
	gwIP4   [4]byte
	bcastIP netip.Addr

	rxFrames        atomic.Uint64
	txFrames        atomic.Uint64
	activeTCP       atomic.Int64
	totalTCP        atomic.Uint64
	activeUDP       atomic.Int64
	totalUDP        atomic.Uint64
	dnsQueries      atomic.Uint64
	dhcpReplies     atomic.Uint64
	droppedOutbound atomic.Uint64
}

func newNATStack(parent context.Context, cfg Config) (*natStack, error) {
	ctx, cancel := context.WithCancel(parent)
	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{
			ipv4.NewProtocol,
			arp.NewProtocol,
		},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
			icmp.NewProtocol4,
		},
	})

	if err := configureTCPTuning(s); err != nil {
		cancel()
		s.Close()
		return nil, err
	}

	linkAddr := tcpip.LinkAddress(cfg.GatewayMAC)
	ch := channel.New(channelDepth, cfg.MTU+header.EthernetMinimumSize, linkAddr)
	eth := ethernet.New(ch)

	if err := s.CreateNIC(nicID, eth); err != nil {
		cancel()
		s.Close()
		return nil, fmt.Errorf("fastnat: create NIC: %s", err)
	}
	if err := s.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: netip.PrefixFrom(cfg.GatewayIP, cfg.Subnet.Bits()),
	}, stack.AddressProperties{}); err != nil {
		cancel()
		s.Close()
		return nil, fmt.Errorf("fastnat: add gateway address: %s", err)
	}
	if err := s.SetPromiscuousMode(nicID, true); err != nil {
		cancel()
		s.Close()
		return nil, fmt.Errorf("fastnat: promiscuous mode: %s", err)
	}
	if err := s.SetSpoofing(nicID, true); err != nil {
		cancel()
		s.Close()
		return nil, fmt.Errorf("fastnat: spoofing mode: %s", err)
	}
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
	})

	dhcpSrv := newDHCPServer(cfg)
	ns := &natStack{
		cfg:     cfg,
		stack:   s,
		ch:      ch,
		dhcp:    dhcpSrv,
		dns:     newDNSProxy(cfg),
		ctx:     ctx,
		cancel:  cancel,
		tcpSem:  make(chan struct{}, cfg.MaxTCPConns),
		udpSem:  make(chan struct{}, cfg.MaxUDPSessions),
		dnsSem:  make(chan struct{}, cfg.MaxUDPSessions),
		gwIP4:   cfg.GatewayIP.As4(),
		bcastIP: netip.AddrFrom4(dhcpSrv.broadcast),
	}

	tcpFwd := tcp.NewForwarder(s, cfg.TCPReceiveWindow, cfg.MaxTCPConns, ns.handleTCP)
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	udpFwd := udp.NewForwarder(s, ns.handleUDP)
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	return ns, nil
}

func configureTCPTuning(s *stack.Stack) error {
	sack := tcpip.TCPSACKEnabled(true)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack); err != nil {
		return fmt.Errorf("fastnat: enable SACK: %s", err)
	}
	mod := tcpip.TCPModerateReceiveBufferOption(true)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &mod); err != nil {
		return fmt.Errorf("fastnat: moderate receive buffer: %s", err)
	}
	rcv := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4096, Default: 1 << 20, Max: 4 << 20}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		return fmt.Errorf("fastnat: receive buffer range: %s", err)
	}
	snd := tcpip.TCPSendBufferSizeRangeOption{Min: 4096, Default: 1 << 20, Max: 4 << 20}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &snd); err != nil {
		return fmt.Errorf("fastnat: send buffer range: %s", err)
	}
	return nil
}

// injectGuestFrame processes one Ethernet frame received from QEMU.
// If DHCP handles it directly, replyFrame is returned for immediate transmission.
func (n *natStack) injectGuestFrame(frame []byte) []byte {
	n.rxFrames.Add(1)
	if reply, handled := n.dhcp.handleFrame(frame); handled {
		if reply != nil {
			n.dhcpReplies.Add(1)
		}
		return reply
	}
	// With spoofing enabled, gVisor answers ARP requests for any IP, which
	// breaks guest DHCP duplicate-address detection (ARP probes for GuestIP).
	// Only allow ARP requests targeting GatewayIP into the stack.
	if isNonGatewayARPRequest(frame, n.gwIP4) {
		return nil
	}
	copied := make([]byte, len(frame))
	copy(copied, frame)
	pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData(copied),
	})
	n.ch.InjectInbound(0, pkt)
	pkt.DecRef()
	return nil
}

func isNonGatewayARPRequest(frame []byte, gwIP [4]byte) bool {
	if len(frame) < 42 || binary.BigEndian.Uint16(frame[12:14]) != 0x0806 {
		return false
	}
	// ARP op == 1 (request), Ethernet (1), IPv4 (0x0800), hlen=6, plen=4.
	if binary.BigEndian.Uint16(frame[14:16]) != 1 ||
		binary.BigEndian.Uint16(frame[16:18]) != etherTypeIPv4 ||
		frame[18] != 6 || frame[19] != 4 ||
		binary.BigEndian.Uint16(frame[20:22]) != 1 {
		return false
	}
	return !bytes.Equal(frame[38:42], gwIP[:])
}

func (n *natStack) isBlockedForwardTarget(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() {
		return true
	}
	if ip == n.bcastIP || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return true
	}
	return false
}

func (n *natStack) readOutboundFrame(ctx context.Context) ([]byte, bool) {
	pkt := n.ch.ReadContext(ctx)
	if pkt == nil {
		return nil, false
	}
	view := pkt.ToView()
	pkt.DecRef()
	if view == nil {
		return nil, false
	}
	raw := view.AsSlice()
	out := make([]byte, len(raw))
	copy(out, raw)
	view.Release()
	n.txFrames.Add(1)
	return out, true
}

func (n *natStack) handleTCP(r *tcp.ForwarderRequest) {
	id := r.ID()
	if n.isBlockedForwardTarget(id.Local.Addr()) {
		r.Complete(true)
		return
	}
	dstAddr := id.Local.String()

	select {
	case n.tcpSem <- struct{}{}:
	default:
		r.Complete(true)
		return
	}

	n.activeTCP.Add(1)
	n.totalTCP.Add(1)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer n.activeTCP.Add(-1)
		defer func() { <-n.tcpSem }()

		// Dial the host destination before completing the guest handshake so
		// connection-refused errors propagate as a proper TCP RST to the guest.
		hostConn, dialErr := n.cfg.DialContext(n.ctx, "tcp", dstAddr)
		if dialErr != nil {
			r.Complete(true)
			return
		}
		defer hostConn.Close()
		if tc, ok := hostConn.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}

		var wq waiter.Queue
		ep, err := r.CreateEndpoint(&wq)
		if err != nil {
			r.Complete(true)
			return
		}
		r.Complete(false)
		ep.SocketOptions().SetKeepAlive(true)

		guestConn := gonet.NewTCPConn(&wq, ep)
		defer guestConn.Close()

		copyBidirectional(n.ctx, guestConn, hostConn)
	}()
}

func (n *natStack) handleUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	if !id.Local.IsValid() {
		return false
	}

	if id.Local.Port() == 53 && isGatewayIP(id.Local.Addr(), n.cfg.GatewayIP) {
		select {
		case n.dnsSem <- struct{}{}:
		default:
			return true
		}
		var wq waiter.Queue
		ep, err := r.CreateEndpoint(&wq)
		if err != nil {
			<-n.dnsSem
			return false
		}
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			defer func() { <-n.dnsSem }()
			n.serveDNSConn(gonet.NewUDPConn(&wq, ep))
		}()
		return true
	}

	if n.isBlockedForwardTarget(id.Local.Addr()) {
		return true
	}

	select {
	case n.udpSem <- struct{}{}:
	default:
		return true
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		<-n.udpSem
		return false
	}

	dstAddr := id.Local.String()
	n.activeUDP.Add(1)
	n.totalUDP.Add(1)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer n.activeUDP.Add(-1)
		defer func() { <-n.udpSem }()
		n.proxyUDP(gonet.NewUDPConn(&wq, ep), dstAddr)
	}()
	return true
}

func (n *natStack) serveDNSConn(guestConn *gonet.UDPConn) {
	defer guestConn.Close()
	buf := make([]byte, maxDNSWireSize)
	for {
		_ = guestConn.SetReadDeadline(time.Now().Add(time.Second))
		nr, err := guestConn.Read(buf)
		if err != nil {
			return
		}
		n.dnsQueries.Add(1)
		resp, err := n.dns.handleQuery(n.ctx, buf[:nr])
		if err != nil || len(resp) == 0 {
			continue
		}
		_, _ = guestConn.Write(resp)
	}
}

func (n *natStack) proxyUDP(guestConn *gonet.UDPConn, dstAddr string) {
	defer guestConn.Close()
	hostConn, err := n.cfg.DialUDP(n.ctx, dstAddr)
	if err != nil {
		return
	}
	defer hostConn.Close()

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	pollStep := min(5*time.Second, n.cfg.IdleUDPTimeout)
	if pollStep < 50*time.Millisecond {
		pollStep = 50 * time.Millisecond
	}

	stop := context.AfterFunc(n.ctx, func() {
		_ = guestConn.Close()
		_ = hostConn.Close()
	})
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer guestConn.Close()
		buf := make([]byte, maxEthernetFrameSize)
		for {
			_ = hostConn.SetReadDeadline(time.Now().Add(pollStep))
			nr, rerr := hostConn.Read(buf)
			if rerr != nil {
				var ne net.Error
				if errors.As(rerr, &ne) && ne.Timeout() {
					if time.Since(time.Unix(0, lastActivity.Load())) < n.cfg.IdleUDPTimeout {
						continue
					}
				}
				return
			}
			lastActivity.Store(time.Now().UnixNano())
			if _, werr := guestConn.Write(buf[:nr]); werr != nil {
				return
			}
		}
	}()

	buf := make([]byte, maxEthernetFrameSize)
	for {
		_ = guestConn.SetReadDeadline(time.Now().Add(pollStep))
		nr, rerr := guestConn.Read(buf)
		if rerr != nil {
			var ne net.Error
			if errors.As(rerr, &ne) && ne.Timeout() {
				if time.Since(time.Unix(0, lastActivity.Load())) < n.cfg.IdleUDPTimeout {
					continue
				}
			}
			break
		}
		lastActivity.Store(time.Now().UnixNano())
		if _, werr := hostConn.Write(buf[:nr]); werr != nil {
			break
		}
	}
	_ = hostConn.Close()
	<-done
}

func copyBidirectional(ctx context.Context, a, b net.Conn) {
	stop := context.AfterFunc(ctx, func() {
		_ = a.Close()
		_ = b.Close()
	})
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if copyHalf(a, b) != nil {
			_ = a.Close()
			_ = b.Close()
		}
	}()
	if copyHalf(b, a) != nil {
		_ = a.Close()
		_ = b.Close()
	}
	<-done
}

func copyHalf(dst, src net.Conn) error {
	bufPtr := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufPtr)
	_, err := io.CopyBuffer(dst, src, *bufPtr)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	return err
}

func (n *natStack) stats() Stats {
	return Stats{
		RxFrames:        n.rxFrames.Load(),
		TxFrames:        n.txFrames.Load(),
		ActiveTCP:       n.activeTCP.Load(),
		TotalTCP:        n.totalTCP.Load(),
		ActiveUDP:       n.activeUDP.Load(),
		TotalUDP:        n.totalUDP.Load(),
		DNSQueries:      n.dnsQueries.Load(),
		DHCPReplies:     n.dhcpReplies.Load(),
		DroppedOutbound: n.droppedOutbound.Load(),
	}
}

func (n *natStack) close() {
	n.cancel()
	n.ch.Close()
	n.stack.Close()
	n.wg.Wait()
}

// isClosedErr checks whether err indicates a normal shutdown.
func isClosedErr(err error) bool {
	return err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled)
}
