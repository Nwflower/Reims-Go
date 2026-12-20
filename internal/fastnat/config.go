// Package fastnat provides a pure-Go, zero-driver, high-throughput user-mode NAT
// network backend for QEMU's `-netdev stream` (AF_UNIX) interface, powered by
// gVisor's in-process TCP/IP stack (gvisor.dev/gvisor/pkg/tcpip).
package fastnat

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

const (
	// DefaultSubnet is the isolated IPv4 subnet assigned to the guest VM.
	DefaultSubnet = "10.88.0.0/24"
	// DefaultMTU is the standard Ethernet payload MTU.
	DefaultMTU = 1500
	// DefaultMaxTCPConns bounds concurrent guest-initiated TCP flows.
	DefaultMaxTCPConns = 1024
	// DefaultMaxUDPSessions bounds concurrent guest-initiated UDP NAT flows.
	DefaultMaxUDPSessions = 512
	// DefaultIdleUDPTimeout closes idle UDP NAT sessions after inactivity.
	DefaultIdleUDPTimeout = 60 * time.Second
	// DefaultTCPReceiveWindow sets the gVisor TCP forwarder receive window.
	DefaultTCPReceiveWindow = 2 << 20 // 2 MiB
	// DefaultDNSTimeout bounds upstream DNS resolution per query.
	DefaultDNSTimeout = 5 * time.Second
)

var defaultGatewayMAC = net.HardwareAddr{0x52, 0x54, 0x00, 0x12, 0x34, 0x01}

// Config configures a fastnat Bridge and its embedded gVisor TCP/IP stack.
type Config struct {
	// SocketPath is the AF_UNIX socket path that QEMU connects to via
	// `-netdev stream,server=off,addr.type=unix,addr.path=<SocketPath>`.
	SocketPath string

	// Subnet is the IPv4 guest subnet (default 10.88.0.0/24).
	Subnet netip.Prefix

	// GatewayIP is the virtual router/DNS IP (default: first host IP in Subnet).
	GatewayIP netip.Addr

	// GuestIP is the DHCP-assigned guest IP (default: second host IP in Subnet).
	GuestIP netip.Addr

	// GatewayMAC is the Ethernet MAC address of the virtual router.
	GatewayMAC net.HardwareAddr

	// MTU is the IP MTU (default 1500, range 576..9000).
	MTU uint32

	// DNSServers overrides host resolver lookup with raw UDP DNS forwarding to
	// these upstream IPv4/IPv6 addresses (port 53). When empty, queries are
	// resolved via the host OS resolver.
	DNSServers []netip.Addr

	// DialContext dials outbound TCP connections on the host.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)

	// DialUDP dials outbound UDP sockets on the host.
	DialUDP func(ctx context.Context, addr string) (net.Conn, error)

	// Resolver overrides net.DefaultResolver for host DNS queries (tests).
	Resolver *net.Resolver

	// MaxTCPConns limits concurrent forwarded TCP connections.
	MaxTCPConns int

	// MaxUDPSessions limits concurrent forwarded UDP sessions.
	MaxUDPSessions int

	// IdleUDPTimeout is the inactivity timeout for UDP NAT sessions.
	IdleUDPTimeout time.Duration

	// TCPReceiveWindow is the gVisor TCP forwarder receive window in bytes.
	TCPReceiveWindow int

	// DNSTimeout bounds individual DNS lookups.
	DNSTimeout time.Duration

	// Logger receives diagnostic messages when non-nil.
	Logger func(format string, args ...any)
}

func (c Config) normalized() (Config, error) {
	out := c
	if !out.Subnet.IsValid() {
		out.Subnet = netip.MustParsePrefix(DefaultSubnet)
	}
	out.Subnet = out.Subnet.Masked()
	if !out.Subnet.Addr().Is4() || out.Subnet.Bits() > 30 || out.Subnet.Bits() < 8 {
		return Config{}, fmt.Errorf("fastnat: invalid IPv4 subnet %q (prefix length must be 8..30)", out.Subnet)
	}
	if !out.GatewayIP.IsValid() {
		out.GatewayIP = out.Subnet.Addr().Next()
	}
	if !out.GuestIP.IsValid() {
		out.GuestIP = out.GatewayIP.Next()
	}
	if !out.GatewayIP.Is4() || !out.Subnet.Contains(out.GatewayIP) {
		return Config{}, fmt.Errorf("fastnat: gateway IP %v is not within subnet %v", out.GatewayIP, out.Subnet)
	}
	if !out.GuestIP.Is4() || !out.Subnet.Contains(out.GuestIP) || out.GuestIP == out.GatewayIP {
		return Config{}, fmt.Errorf("fastnat: guest IP %v is invalid for subnet %v", out.GuestIP, out.Subnet)
	}
	if len(out.GatewayMAC) == 0 {
		out.GatewayMAC = append(net.HardwareAddr(nil), defaultGatewayMAC...)
	} else if len(out.GatewayMAC) != 6 || out.GatewayMAC[0]&1 != 0 {
		return Config{}, fmt.Errorf("fastnat: invalid unicast gateway MAC %q", out.GatewayMAC)
	} else {
		out.GatewayMAC = append(net.HardwareAddr(nil), out.GatewayMAC...)
	}
	if out.MTU == 0 {
		out.MTU = DefaultMTU
	}
	if out.MTU < 576 || out.MTU > 9000 {
		return Config{}, fmt.Errorf("fastnat: MTU %d out of range [576, 9000]", out.MTU)
	}
	if out.MaxTCPConns <= 0 {
		out.MaxTCPConns = DefaultMaxTCPConns
	}
	if out.MaxUDPSessions <= 0 {
		out.MaxUDPSessions = DefaultMaxUDPSessions
	}
	if out.IdleUDPTimeout <= 0 {
		out.IdleUDPTimeout = DefaultIdleUDPTimeout
	}
	if out.TCPReceiveWindow <= 0 {
		out.TCPReceiveWindow = DefaultTCPReceiveWindow
	}
	if out.DNSTimeout <= 0 {
		out.DNSTimeout = DefaultDNSTimeout
	}
	if out.DialContext == nil {
		d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		out.DialContext = d.DialContext
	}
	if out.DialUDP == nil {
		d := &net.Dialer{Timeout: 5 * time.Second}
		out.DialUDP = func(ctx context.Context, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "udp", addr)
		}
	}
	if out.Resolver == nil {
		out.Resolver = net.DefaultResolver
	}
	if out.Logger == nil {
		out.Logger = func(string, ...any) {}
	}
	return out, nil
}

// QEMUArgs builds the QEMU `-netdev stream` and `-device virtio-net-pci` flags
// for attaching a guest NIC to a fastnat AF_UNIX socket.
func QEMUArgs(netdevID, deviceID, mac, socketPath string) ([]string, error) {
	netdevID = strings.TrimSpace(netdevID)
	deviceID = strings.TrimSpace(deviceID)
	socketPath = strings.TrimSpace(socketPath)
	if netdevID == "" || deviceID == "" {
		return nil, errors.New("fastnat: netdevID and deviceID are required")
	}
	if socketPath == "" {
		return nil, errors.New("fastnat: socketPath is required")
	}
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
		return nil, fmt.Errorf("fastnat: invalid guest MAC %q", mac)
	}
	escapedPath := strings.ReplaceAll(socketPath, ",", ",,")
	netdev := fmt.Sprintf("stream,id=%s,server=off,addr.type=unix,addr.path=%s,reconnect-ms=1000", netdevID, escapedPath)
	device := fmt.Sprintf("virtio-net-pci,netdev=%s,id=%s,mac=%s", netdevID, deviceID, strings.ToLower(hw.String()))
	return []string{"-netdev", netdev, "-device", device}, nil
}
