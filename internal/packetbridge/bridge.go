// Package packetbridge 为不同物理出口提供隔离的用户态以太网转发。
package packetbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/privsock"
)

const bridgeSendQueueSize = 512

// writeStallTimeout 是单帧写超时。QEMU 在客体 RX 队列没有可用缓冲时主动停止读取通道，
// 期间写会阻塞；超时后丢帧而不是关闭通道，等对端恢复读取。
const writeStallTimeout = 30 * time.Second

type Config struct {
	AdapterGUID  string
	AdapterIndex int
	GuestMAC     string
	Port         int
	SocketPath   string
	VMDir        string
	QEMUPath     string
	// FyRunPath selects RVS1 instead of QEMU. SocketPath then names a
	// local Windows pipe or an absolute Linux Unix socket.
	FyRunPath string
	Wireless  *bool
}

// uplinkHub 按物理出口共享单一 Npcap 捕获句柄与事件驱动收包协程，避免多台 VM 复制 N 份内核流量。
type uplinkHub struct {
	key        string
	guid       string
	wireless   bool
	hostMAC    net.HardwareAddr
	capture    *capture
	host       *hostLink
	hostSend   chan hostPacket
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	mu         sync.RWMutex
	bridges    map[*Bridge]bool
	bridgeSnap atomic.Pointer[[]*Bridge]
	// refs 由 hubRegistry 保护，包含正在创建监听端点、尚未挂载的桥接。
	refs int
}

var hubRegistry = struct {
	sync.Mutex
	byGUID map[string]*uplinkHub
}{byGUID: map[string]*uplinkHub{}}

type Bridge struct {
	cfg                     Config
	translator              *translator
	hub                     *uplinkHub
	listener                net.Listener
	ctx                     context.Context
	cancel                  context.CancelFunc
	wg                      sync.WaitGroup
	mu                      sync.Mutex
	conn                    net.Conn
	closed                  bool
	sendCh                  chan []byte
	sent, received, dropped atomic.Uint64
}

func resolveAdapter(guid string, index int, wirelessOverride *bool) (*adapterInterface, bool, error) {
	iface, err := resolveInterface(guid, index)
	if err != nil {
		return nil, false, err
	}
	if iface.Flags&net.FlagUp == 0 {
		return nil, false, networkmsg.Error("uplink_down", nil)
	}
	var wireless bool
	if wirelessOverride != nil {
		wireless = *wirelessOverride
	} else {
		w, err := adapterIsWireless(index)
		if err != nil {
			return nil, false, err
		}
		wireless = w
	}
	return iface, wireless, nil
}

// CheckAdapter 只验证所选出口可打开并激活，不发送报文或创建转发通道。
func CheckAdapter(guid string, index int) error {
	iface, wireless, err := resolveAdapter(guid, index, nil)
	if err != nil {
		return err
	}
	cap, err := openCapture(iface.captureGUID, iface.HardwareAddr.String(), !wireless)
	if err == nil {
		cap.close()
	}
	return err
}

func retainRegisteredHub(key string) *uplinkHub {
	hubRegistry.Lock()
	defer hubRegistry.Unlock()
	h := hubRegistry.byGUID[key]
	if h != nil {
		h.refs++
	}
	return h
}

func acquireHub(guid string, index int, wirelessOverride *bool) (*uplinkHub, error) {
	iface, wireless, err := resolveAdapter(guid, index, wirelessOverride)
	if err != nil {
		return nil, err
	}
	key := strings.ToLower(strings.TrimSpace(guid))
	if existing := retainRegisteredHub(key); existing != nil {
		return existing, nil
	}

	cap, err := openCapture(iface.captureGUID, iface.HardwareAddr.String(), !wireless)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &uplinkHub{
		key:      key,
		guid:     guid,
		wireless: wireless,
		hostMAC:  append(net.HardwareAddr(nil), iface.HardwareAddr...),
		capture:  cap,
		host:     newHostLink(iface.Interface),
		hostSend: make(chan hostPacket, bridgeSendQueueSize),
		ctx:      ctx,
		cancel:   cancel,
		bridges:  map[*Bridge]bool{},
		refs:     1,
	}

	hubRegistry.Lock()
	if existing := hubRegistry.byGUID[key]; existing != nil {
		existing.refs++
		hubRegistry.Unlock()
		cancel()
		cap.close()
		return existing, nil
	}
	// 先登记接收协程，再发布 hub，关闭者始终能等待完整的协程生命周期。
	h.wg.Add(2)
	hubRegistry.byGUID[key] = h
	hubRegistry.Unlock()

	go h.receive()
	go h.writeHost()
	return h, nil
}

func (h *uplinkHub) refreshBridgeSnapshotLocked() {
	list := make([]*Bridge, 0, len(h.bridges))
	for b := range h.bridges {
		list = append(list, b)
	}
	h.bridgeSnap.Store(&list)
}

func attachBridge(h *uplinkHub, b *Bridge) {
	hubRegistry.Lock()
	h.mu.Lock()
	h.bridges[b] = true
	h.refreshBridgeSnapshotLocked()
	h.mu.Unlock()
	hubRegistry.Unlock()
}

func releaseBridgeFromHub(h *uplinkHub, b *Bridge) {
	if h == nil {
		return
	}
	var shutdown bool
	hubRegistry.Lock()
	h.mu.Lock()
	if b != nil {
		if !h.bridges[b] {
			h.mu.Unlock()
			hubRegistry.Unlock()
			return
		}
		delete(h.bridges, b)
		h.refreshBridgeSnapshotLocked()
	}
	h.refs--
	if h.refs == 0 && hubRegistry.byGUID[h.key] == h {
		delete(hubRegistry.byGUID, h.key)
		shutdown = true
	}
	h.mu.Unlock()
	hubRegistry.Unlock()

	if shutdown {
		h.cancel()
		h.capture.signalClose()
		h.wg.Wait()
		h.capture.close()
	}
}

func (h *uplinkHub) snapshotBridges() []*Bridge {
	if snap := h.bridgeSnap.Load(); snap != nil {
		return *snap
	}
	h.mu.RLock()
	list := make([]*Bridge, 0, len(h.bridges))
	for b := range h.bridges {
		list = append(list, b)
	}
	h.mu.RUnlock()
	return list
}

func (h *uplinkHub) receive() {
	defer h.wg.Done()
	for {
		if h.ctx.Err() != nil {
			return
		}
		if err := h.capture.wait(h.ctx); err != nil {
			if h.ctx.Err() != nil {
				return
			}
		}
		for {
			if h.ctx.Err() != nil {
				return
			}
			frame, err := h.capture.read()
			if err != nil {
				select {
				case <-h.ctx.Done():
					return
				case <-time.After(time.Second):
				}
				_ = h.capture.reopen()
				break
			}
			if frame == nil {
				break
			}
			h.dispatchInbound(frame)
		}
	}
}

func (h *uplinkHub) dispatchInbound(frame []byte) {
	if len(frame) < 14 {
		return
	}
	// Npcap 可能在过滤后根据 Wi-Fi 元数据补上 802.1Q 优先级标签，只剥离单层 VID 0。
	if binary.BigEndian.Uint16(frame[12:14]) == 0x8100 {
		if len(frame) < 18 || binary.BigEndian.Uint16(frame[14:16])&0x0fff != 0 {
			return
		}
		// capture.read 已复制整帧，只需将两个 MAC 地址移到内层协议字段前。
		copy(frame[4:16], frame[:12])
		frame = frame[4:]
	}
	bridges := h.snapshotBridges()
	// 物理发送与宿主接收注入都会被捕获，不能再次回送到客体。
	for _, b := range bridges {
		if bytes.Equal(frame[6:12], b.translator.guest) {
			return
		}
	}
	if bytes.Equal(frame[6:12], h.hostMAC) {
		// WLAN 转换后的客体出站帧也使用宿主 MAC，但其源 IP 不属于宿主。
		if !h.host.fromHost(frame) {
			return
		}
		for _, b := range bridges {
			if packet, ok := b.translator.hostInbound(frame); ok {
				mtu := h.host.mtu
				if b.cfg.FyRunPath != "" {
					mtu = min(mtu, maxSwitchFrame-14)
				}
				packets := normalizeHostFrames(packet, mtu)
				if len(packets) == 0 {
					b.dropped.Add(1)
				}
				for _, packet := range packets {
					b.enqueue(packet)
					b.received.Add(1)
				}
			}
		}
		return
	}
	for _, b := range bridges {
		if packet, ok := b.translator.inbound(frame); ok {
			b.enqueue(packet)
			b.received.Add(1)
		}
	}
}

// forwardLocal 在同出口虚拟机之间直接做非阻塞本地转发，绝不因某台客体阻塞拖慢发送方。
func (h *uplinkHub) forwardLocal(sender *Bridge, frame []byte) (unicastDelivered bool) {
	bridges := h.snapshotBridges()
	isMulticast := frame[0]&1 != 0
	for _, peer := range bridges {
		if peer == sender {
			continue
		}
		if isMulticast || bytes.Equal(frame[:6], peer.translator.guest) {
			peer.enqueue(append([]byte(nil), frame...))
			if !isMulticast {
				unicastDelivered = true
			}
		}
	}
	return unicastDelivered
}

func openBridgeListener(cfg *Config) (net.Listener, error) {
	address, err := cfg.endpoint()
	if err != nil {
		return nil, err
	}
	if cfg.FyRunPath != "" {
		l, err := listenSwitch(address)
		if err != nil {
			return nil, networkmsg.Error("packet_loopback", err)
		}
		return l, nil
	}
	if err := privsock.Prepare(cfg.SocketPath); err != nil {
		return nil, networkmsg.Error("packet_loopback", err)
	}
	if info, err := os.Lstat(cfg.SocketPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, networkmsg.Error("packet_loopback", errors.New("unix socket path is a symlink"))
	}
	_ = os.Remove(cfg.SocketPath)
	l, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		return nil, networkmsg.Error("packet_loopback", err)
	}
	return l, nil
}

func Open(cfg Config) (*Bridge, error) {
	if _, err := cfg.endpoint(); err != nil {
		return nil, err
	}
	if cfg.VMDir == "" || (cfg.QEMUPath == "" && cfg.FyRunPath == "") {
		return nil, networkmsg.Error("packet_peer", nil)
	}
	guest, err := net.ParseMAC(cfg.GuestMAC)
	if err != nil || len(guest) != 6 || guest[0]&1 != 0 {
		return nil, networkmsg.Error("mac_invalid", nil)
	}
	hub, err := acquireHub(cfg.AdapterGUID, cfg.AdapterIndex, cfg.Wireless)
	if err != nil {
		return nil, err
	}
	listener, err := openBridgeListener(&cfg)
	if err != nil {
		// 监听失败也要释放预留引用，不影响已经挂载或正在创建的其他桥接。
		releaseBridgeFromHub(hub, nil)
		return nil, err
	}
	return hub.connectBridge(cfg, guest, listener), nil
}

func (hub *uplinkHub) connectBridge(cfg Config, guest net.HardwareAddr, listener net.Listener) *Bridge {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Bridge{
		cfg:        cfg,
		translator: newTranslator(guest, hub.hostMAC, hub.wireless),
		hub:        hub,
		listener:   listener,
		ctx:        ctx,
		cancel:     cancel,
		sendCh:     make(chan []byte, bridgeSendQueueSize),
	}
	attachBridge(hub, b)
	b.wg.Add(2)
	go b.accept()
	go b.writeGuest()
	return b
}

func (b *Bridge) Port() int                      { return b.cfg.Port }
func (b *Bridge) SocketPath() string             { return b.cfg.SocketPath }
func (b *Bridge) Config() Config                 { return b.cfg }
func (b *Bridge) Stats() (sent, received uint64) { return b.sent.Load(), b.received.Load() }
func (b *Bridge) Dropped() uint64                { return b.dropped.Load() }

// WaitConnected waits for authentication and any required switch greeting.
func (b *Bridge) WaitConnected(ctx context.Context) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		connected, closed := b.conn != nil, b.closed
		b.mu.Unlock()
		if closed {
			return net.ErrClosed
		}
		if connected {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.ctx.Done():
			return net.ErrClosed
		case <-ticker.C:
		}
	}
}

func (b *Bridge) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.cancel()
	if b.listener != nil {
		_ = b.listener.Close()
	}
	if b.conn != nil {
		_ = b.conn.Close()
	}
	b.mu.Unlock()

	releaseBridgeFromHub(b.hub, b)
	b.wg.Wait()
	// UnixListener.Close 已删除所属端点，不能再删除可能已被新通道复用的路径。
}

func (b *Bridge) accept() {
	defer b.wg.Done()
	pending := make(chan struct{}, 16)
	for {
		conn, err := b.listener.Accept()
		if err != nil {
			return
		}
		select {
		case pending <- struct{}{}:
			b.wg.Add(1)
			go func() {
				defer b.wg.Done()
				defer func() { <-pending }()
				b.serveGuest(conn)
			}()
		default:
			conn.Close()
		}
	}
}

func (b *Bridge) serveGuest(conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	// 鉴权前不读取帧，也不把连接发布为就绪；其他进程不能占住接收循环。
	if err := authorizePeer(ctx, conn, b.cfg); err != nil {
		return
	}
	stop := context.AfterFunc(b.ctx, func() { conn.Close() })
	defer stop()
	b.mu.Lock()
	// Publish only after the greeting so queued traffic cannot precede RVS1.
	if b.closed || b.conn != nil || !b.cfg.greet(conn) {
		b.mu.Unlock()
		return
	}
	b.conn = conn
	b.mu.Unlock()
	var send func([][]byte) int
	if b.hub != nil && b.hub.capture != nil {
		send = b.hub.capture.writePackets
	}
	b.readGuest(conn, send)
	b.mu.Lock()
	if b.conn == conn {
		b.conn = nil
	}
	b.mu.Unlock()
}

const (
	maxGuestFrame = 65536
	maxGuestBatch = 32
)

// Only wait for the first complete frame. Drain complete neighbours already
// buffered by this read without adding a batching timer to ARP or interactive traffic.
// send consumes the borrowed slices synchronously, before the reader reuses them.
func (b *Bridge) readGuest(conn io.Reader, send func([][]byte) int) {
	wire := b.cfg.framing()
	br := bufio.NewReaderSize(conn, 4+maxGuestFrame)
	packets := make([][]byte, 0, maxGuestBatch)
	for {
		header, err := br.Peek(wire.header)
		if err != nil {
			return
		}
		n := wire.length(header)
		if n < 14 || n > wire.limit {
			return
		}
		if _, err := br.Peek(wire.header + n); err != nil {
			return
		}
		data, _ := br.Peek(br.Buffered())
		packets = packets[:0]
		used := 0
		for len(data)-used >= wire.header && len(packets) < maxGuestBatch {
			size := wire.length(data[used:])
			if size < 14 || size > wire.limit || size > len(data)-used-wire.header {
				break // Flush valid frames before waiting for or rejecting the next one.
			}
			end := used + wire.header + size
			frame := data[used+wire.header : end : end]
			used = end
			if b.translator == nil || !bytes.Equal(frame[6:12], b.translator.guest) {
				continue
			}
			b.translator.learnGuest(frame)
			if b.hub != nil && (b.hub.forwardLocal(b, frame) || b.hub.forwardHost(b, frame)) {
				continue
			}
			if packet, ok := b.translator.outbound(frame); ok {
				packets = append(packets, packet)
			}
		}
		if len(packets) > 0 && send != nil {
			sent := send(packets)
			b.sent.Add(uint64(sent))
			b.dropped.Add(uint64(len(packets) - sent))
		}
		_, _ = br.Discard(used)
	}
}

func (b *Bridge) enqueue(frame []byte) {
	if b.sendCh == nil {
		return
	}
	select {
	case b.sendCh <- frame:
	default:
		b.dropped.Add(1)
	}
}

func (b *Bridge) writeGuest() {
	defer b.wg.Done()
	wire := b.cfg.framing()
	writeBuf := make([]byte, wire.header+wire.limit)
	for {
		select {
		case <-b.ctx.Done():
			return
		case frame := <-b.sendCh:
			b.writeFrame(writeBuf, frame)
		}
	}
}

func (b *Bridge) writeFrame(buf, frame []byte) {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return
	}
	wire := b.cfg.framing()
	if wire.header == 2 && (len(frame) < 14 || len(frame) > wire.limit) {
		b.dropped.Add(1)
		return
	}
	needed := wire.header + len(frame)
	var packet []byte
	if needed <= len(buf) {
		packet = buf[:needed]
	} else {
		packet = make([]byte, needed)
	}
	wire.putLength(packet, len(frame))
	copy(packet[wire.header:], frame)
	// 客体暂时不接收时 QEMU 会停止读取该通道，这是正常流控而不是链路故障。
	// 整帧都没有写出去就丢掉这一帧继续，不关闭通道；部分写出后出错会让长度头与
	// 帧体错位，仍按故障关闭。
	_ = conn.SetWriteDeadline(time.Now().Add(writeStallTimeout))
	for len(packet) > 0 {
		n, err := conn.Write(packet)
		if err != nil || n == 0 {
			if n == 0 && len(packet) == needed && errors.Is(err, os.ErrDeadlineExceeded) {
				b.dropped.Add(1)
				return
			}
			conn.Close()
			return
		}
		packet = packet[n:]
	}
}
