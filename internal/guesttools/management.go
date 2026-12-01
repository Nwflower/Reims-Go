package guesttools

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

// managementRelay 只过滤独立管理网卡的 DHCP 响应，桥接主网卡不经过此通道。
type managementRelay struct {
	out, in         net.Listener
	mu              sync.Mutex
	outConn, inConn net.Conn
	closed          bool
}

func newManagementRelay(outPort, inPort int) (*managementRelay, error) {
	out, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", outPort))
	if err != nil {
		return nil, err
	}
	in, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", inPort))
	if err != nil {
		out.Close()
		return nil, err
	}
	r := &managementRelay{out: out, in: in}
	go r.acceptInput()
	go r.acceptOutput()
	return r, nil
}

func (r *managementRelay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	_ = r.out.Close()
	_ = r.in.Close()
	if r.outConn != nil {
		_ = r.outConn.Close()
	}
	if r.inConn != nil {
		_ = r.inConn.Close()
	}
}

func (r *managementRelay) acceptInput() {
	for {
		conn, err := r.in.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			conn.Close()
			return
		}
		r.inConn = conn
		r.mu.Unlock()
		_, _ = io.Copy(io.Discard, conn)
		r.mu.Lock()
		if r.inConn == conn {
			r.inConn = nil
		}
		r.mu.Unlock()
		conn.Close()
	}
}

func (r *managementRelay) acceptOutput() {
	for {
		conn, err := r.out.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			conn.Close()
			return
		}
		r.outConn = conn
		r.mu.Unlock()
		r.forward(conn)
		r.mu.Lock()
		if r.outConn == conn {
			r.outConn = nil
		}
		r.mu.Unlock()
		conn.Close()
	}
}

func (r *managementRelay) forward(conn net.Conn) {
	for {
		var size [4]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(size[:])
		if n < 14 || n > 65536 {
			return
		}
		frame := make([]byte, n)
		if _, err := io.ReadFull(conn, frame); err != nil {
			return
		}
		stripManagementRoutes(frame)
		packet := append(size[:], frame...)
		r.mu.Lock()
		target := r.inConn
		r.mu.Unlock()
		if target == nil {
			continue
		}
		_ = target.SetWriteDeadline(time.Now().Add(3 * time.Second))
		for len(packet) > 0 {
			n, err := target.Write(packet)
			if err != nil {
				target.Close()
				break
			}
			packet = packet[n:]
		}
	}
}

// 管理链路不发布默认路由、DNS、搜索域或代理，避免干扰桥接主网卡。
func stripManagementRoutes(frame []byte) {
	if len(frame) < 14 || binary.BigEndian.Uint16(frame[12:14]) != 0x800 {
		return
	}
	ip := frame[14:]
	if len(ip) < 20 || ip[0]>>4 != 4 || ip[9] != 17 || binary.BigEndian.Uint16(ip[6:8])&0x3fff != 0 {
		return
	}
	header := int(ip[0]&15) * 4
	if header < 20 || len(ip) < header+8 {
		return
	}
	udp := ip[header:]
	length := int(binary.BigEndian.Uint16(udp[4:6]))
	if length < 248 || length > len(udp) || binary.BigEndian.Uint16(udp[:2]) != 67 || binary.BigEndian.Uint16(udp[2:4]) != 68 {
		return
	}
	payload := udp[8:length]
	if payload[0] != 2 || binary.BigEndian.Uint32(payload[236:240]) != 0x63825363 {
		return
	}
	changed := false
	defer func() {
		if changed {
			udp[6], udp[7] = 0, 0
		}
	}()
	for p := 240; p < len(payload); {
		start := p
		option := payload[p]
		p++
		if option == 255 {
			break
		}
		if option == 0 {
			continue
		}
		if p >= len(payload) {
			return
		}
		n := int(payload[p])
		p++
		if p+n > len(payload) {
			return
		}
		switch option {
		case 3, 6, 15, 119, 121, 249, 252:
			clear(payload[start : p+n])
			changed = true
		}
		p += n
	}
	// IPv4 UDP 允许零校验和，报文长度及 IP 头不变。
}

// EnsureManagementNetwork 在界面进程重启后复用已保存端口，QEMU 自动重新连接。
func (s *Server) EnsureManagementNetwork(cfg VMConfig) (VMConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.management[cfg.VMName]; existing != nil {
		cfg.ManagementOutPort = existing.out.Addr().(*net.TCPAddr).Port
		cfg.ManagementInPort = existing.in.Addr().(*net.TCPAddr).Port
		return cfg, nil
	}
	relay, err := newManagementRelay(cfg.ManagementOutPort, cfg.ManagementInPort)
	if err != nil {
		return cfg, networkmsg.Error("management_channel", err)
	}
	if s.management == nil {
		s.management = map[string]*managementRelay{}
	}
	s.management[cfg.VMName] = relay
	cfg.ManagementOutPort = relay.out.Addr().(*net.TCPAddr).Port
	cfg.ManagementInPort = relay.in.Addr().(*net.TCPAddr).Port
	return cfg, nil
}

func (s *Server) StopManagementNetwork(vmName string) {
	s.mu.Lock()
	relay := s.management[vmName]
	delete(s.management, vmName)
	s.mu.Unlock()
	if relay != nil {
		relay.close()
	}
}
