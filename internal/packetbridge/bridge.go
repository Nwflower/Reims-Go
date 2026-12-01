// Package packetbridge 为不同物理出口提供隔离的用户态以太网转发。
package packetbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

type Config struct {
	AdapterGUID  string
	AdapterIndex int
	GuestMAC     string
	Port         int
}
type Bridge struct {
	cfg            Config
	translator     *translator
	capture        *capture
	listener       net.Listener
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	mu             sync.Mutex
	writeMu        sync.Mutex
	conn           net.Conn
	closed         bool
	sent, received atomic.Uint64
}

var peers = struct {
	sync.Mutex
	groups map[string]map[*Bridge]bool
}{groups: map[string]map[*Bridge]bool{}}

func Open(cfg Config) (*Bridge, error) {
	guest, err := net.ParseMAC(cfg.GuestMAC)
	if err != nil || len(guest) != 6 || guest[0]&1 != 0 {
		return nil, networkmsg.Error("mac_invalid", nil)
	}
	iface, err := net.InterfaceByIndex(cfg.AdapterIndex)
	if err != nil || len(iface.HardwareAddr) != 6 {
		return nil, networkmsg.Error("adapter_missing", nil)
	}
	if iface.Flags&net.FlagUp == 0 {
		return nil, networkmsg.Error("uplink_down", nil)
	}
	capture, err := openCapture(cfg.AdapterGUID, iface.HardwareAddr.String())
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		capture.close()
		return nil, networkmsg.Error("packet_loopback", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg.Port = listener.Addr().(*net.TCPAddr).Port
	b := &Bridge{cfg: cfg, translator: newTranslator(guest, iface.HardwareAddr), capture: capture, listener: listener, ctx: ctx, cancel: cancel}
	peers.Lock()
	key := strings.ToLower(cfg.AdapterGUID)
	if peers.groups[key] == nil {
		peers.groups[key] = map[*Bridge]bool{}
	}
	peers.groups[key][b] = true
	peers.Unlock()
	b.wg.Add(2)
	go b.accept()
	go b.receive()
	return b, nil
}
func (b *Bridge) Port() int                      { return b.cfg.Port }
func (b *Bridge) Config() Config                 { return b.cfg }
func (b *Bridge) Stats() (sent, received uint64) { return b.sent.Load(), b.received.Load() }
func (b *Bridge) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.cancel()
	b.listener.Close()
	if b.conn != nil {
		b.conn.Close()
	}
	b.mu.Unlock()
	peers.Lock()
	key := strings.ToLower(b.cfg.AdapterGUID)
	delete(peers.groups[key], b)
	if len(peers.groups[key]) == 0 {
		delete(peers.groups, key)
	}
	peers.Unlock()
	b.wg.Wait()
	b.capture.close()
}

func (b *Bridge) accept() {
	defer b.wg.Done()
	for {
		conn, err := b.listener.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			conn.Close()
			return
		}
		b.conn = conn
		b.mu.Unlock()
		b.readGuest(conn)
		b.mu.Lock()
		if b.conn == conn {
			b.conn = nil
		}
		b.mu.Unlock()
		conn.Close()
	}
}

func (b *Bridge) readGuest(conn net.Conn) {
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
		if !bytes.Equal(frame[6:12], b.translator.guest) {
			continue
		}
		// 同一出口的虚拟机可直接互通，出口之间的广播不会交叉。
		peers.Lock()
		var local []*Bridge
		for peer := range peers.groups[strings.ToLower(b.cfg.AdapterGUID)] {
			if peer != b {
				local = append(local, peer)
			}
		}
		peers.Unlock()
		direct := false
		for _, peer := range local {
			if frame[0]&1 != 0 || bytes.Equal(frame[:6], peer.translator.guest) {
				peer.send(frame)
				if frame[0]&1 == 0 {
					direct = true
				}
			}
		}
		if direct {
			continue
		}
		packet, ok := b.translator.outbound(frame)
		if !ok {
			continue
		}
		if err := b.capture.write(packet); err == nil {
			b.sent.Add(1)
		}
	}
}

func (b *Bridge) receive() {
	defer b.wg.Done()
	for {
		select {
		case <-b.ctx.Done():
			return
		default:
		}
		frame, err := b.capture.read()
		if err != nil {
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(time.Second):
			}
			_ = b.capture.reopen()
			continue
		}
		if frame == nil {
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
			continue
		}
		if packet, ok := b.translator.inbound(frame); ok {
			b.send(packet)
			b.received.Add(1)
		}
	}
}

func (b *Bridge) send(frame []byte) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return
	}
	packet := make([]byte, 4+len(frame))
	binary.BigEndian.PutUint32(packet, uint32(len(frame)))
	copy(packet[4:], frame)
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	for len(packet) > 0 {
		n, err := conn.Write(packet)
		if err != nil {
			conn.Close()
			return
		}
		packet = packet[n:]
	}
}
