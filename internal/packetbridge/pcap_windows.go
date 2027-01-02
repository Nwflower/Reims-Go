//go:build windows

package packetbridge

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

type pcapProcs struct {
	dll          *windows.DLL
	create       *windows.Proc
	setSnaplen   *windows.Proc
	setPromisc   *windows.Proc
	setImmediate *windows.Proc
	activate     *windows.Proc
	datalink     *windows.Proc
	compile      *windows.Proc
	setFilter    *windows.Proc
	freeCode     *windows.Proc
	setNonblock  *windows.Proc
	setMode      *windows.Proc
	getEvent     *windows.Proc
	nextEx       *windows.Proc
	sendPacket   func(uintptr, []byte) int32
	sendQueue    func(uintptr, []byte) uint32
	close        *windows.Proc
}

type capture struct {
	procs         *pcapProcs
	handle        uintptr
	hostHandle    uintptr
	event         windows.Handle
	closeEvent    windows.Handle
	mu            sync.Mutex
	closed        bool
	guid, hostMAC string
	promisc       bool
	queueBuf      []byte
	queueFailed   bool
}

var pcapLibrary struct {
	sync.Mutex
	procs *pcapProcs
}

func loadCaptureProcs() (*pcapProcs, error) {
	pcapLibrary.Lock()
	defer pcapLibrary.Unlock()
	if pcapLibrary.procs != nil {
		return pcapLibrary.procs, nil
	}
	path := filepath.Join(os.Getenv("SystemRoot"), "System32", "Npcap", "wpcap.dll")
	handle, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, networkmsg.Error("npcap_missing", nil)
	}
	dll := &windows.DLL{Name: path, Handle: handle}
	find := func(name string) (*windows.Proc, error) {
		return dll.FindProc(name)
	}
	p := &pcapProcs{dll: dll}
	var sendPacket *windows.Proc
	specs := []struct {
		name string
		dst  **windows.Proc
	}{
		{"pcap_create", &p.create},
		{"pcap_set_snaplen", &p.setSnaplen},
		{"pcap_set_promisc", &p.setPromisc},
		{"pcap_set_immediate_mode", &p.setImmediate},
		{"pcap_activate", &p.activate},
		{"pcap_datalink", &p.datalink},
		{"pcap_compile", &p.compile},
		{"pcap_setfilter", &p.setFilter},
		{"pcap_freecode", &p.freeCode},
		{"pcap_setnonblock", &p.setNonblock},
		{"pcap_setmode", &p.setMode},
		{"pcap_getevent", &p.getEvent},
		{"pcap_next_ex", &p.nextEx},
		{"pcap_sendpacket", &sendPacket},
		{"pcap_close", &p.close},
	}
	for _, spec := range specs {
		proc, err := find(spec.name)
		if err != nil {
			_ = windows.FreeLibrary(handle)
			return nil, networkmsg.Error("npcap_missing", err)
		}
		*spec.dst = proc
	}
	p.sendPacket = func(handle uintptr, frame []byte) int32 {
		status, _, _ := sendPacket.Call(handle, uintptr(unsafe.Pointer(&frame[0])), uintptr(len(frame)))
		return int32(status)
	}
	// Older libraries may only have the single-packet API.
	if sendQueue, err := find("pcap_sendqueue_transmit"); err == nil {
		p.sendQueue = func(handle uintptr, buf []byte) uint32 {
			q := pcapSendQueue{uint32(cap(buf)), uint32(len(buf)), &buf[0]}
			n, _, _ := sendQueue.Call(handle, uintptr(unsafe.Pointer(&q)), 0)
			return uint32(n)
		}
	}
	pcapLibrary.procs = p
	return p, nil
}

// Available 每次读取实际安装状态；检测界面不加载 DLL，避免缓存句柄掩盖卸载。
func Available() error {
	dir := filepath.Join(os.Getenv("SystemRoot"), "System32", "Npcap")
	for _, name := range []string{"wpcap.dll", "Packet.dll"} {
		if err := checkNpcapFile(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	path, err := npcapDriverPath()
	if err != nil {
		return networkmsg.Error("npcap_unready", err)
	}
	return checkNpcapFile(path)
}

func checkNpcapFile(path string) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return networkmsg.Error("npcap_missing", err)
	}
	return nil
}

func openCaptureHandle(p *pcapProcs, guid string, promisc bool, mode uintptr, filterText string) (uintptr, windows.Handle, error) {
	if err := Available(); err != nil {
		return 0, 0, err
	}
	if _, err := windows.GUIDFromString(guid); err != nil {
		return 0, 0, networkmsg.Error("adapter_guid_invalid", nil)
	}
	var message [256]byte
	device := append([]byte(`\Device\NPF_`+guid), 0)
	handle, _, _ := p.create.Call(uintptr(unsafe.Pointer(&device[0])), uintptr(unsafe.Pointer(&message[0])))
	if handle == 0 {
		return 0, 0, networkmsg.Error("pcap_open", nil)
	}
	success := false
	defer func() {
		if !success {
			_, _, _ = p.close.Call(handle)
		}
	}()
	promiscVal := uintptr(0)
	if promisc {
		promiscVal = 1
	}
	// 非阻塞 + pcap_getevent 事件驱动，不再设置冗余的 pcap_set_timeout。
	for _, setting := range []struct {
		proc  *windows.Proc
		value uintptr
	}{
		{p.setSnaplen, maxHostCaptureSize},
		{p.setPromisc, promiscVal},
		{p.setImmediate, 1},
	} {
		status, _, _ := setting.proc.Call(handle, setting.value)
		if int32(status) < 0 {
			return 0, 0, networkmsg.Error("pcap_settings", nil)
		}
	}
	status, _, _ := p.activate.Call(handle)
	if int32(status) < 0 {
		return 0, 0, networkmsg.Error("pcap_activate", nil)
	}
	link, _, _ := p.datalink.Call(handle)
	if link != 1 {
		return 0, 0, networkmsg.Error("pcap_link_type", nil)
	}
	status, _, _ = p.setMode.Call(handle, mode)
	if int32(status) < 0 {
		return 0, 0, networkmsg.Error("npcap_host_unsupported", nil)
	}
	var program struct {
		Length       uint32
		_            uint32
		Instructions uintptr
	}
	filter := append([]byte(filterText), 0)
	status, _, _ = p.compile.Call(handle, uintptr(unsafe.Pointer(&program)), uintptr(unsafe.Pointer(&filter[0])), 1, 0xffffffff)
	if int32(status) < 0 {
		return 0, 0, networkmsg.Error("pcap_filter_compile", nil)
	}
	defer p.freeCode.Call(uintptr(unsafe.Pointer(&program)))
	status, _, _ = p.setFilter.Call(handle, uintptr(unsafe.Pointer(&program)))
	if int32(status) < 0 {
		return 0, 0, networkmsg.Error("pcap_filter_apply", nil)
	}
	status, _, _ = p.setNonblock.Call(handle, 1, uintptr(unsafe.Pointer(&message[0])))
	if int32(status) < 0 {
		return 0, 0, networkmsg.Error("pcap_nonblock", nil)
	}
	ev, _, _ := p.getEvent.Call(handle)
	if ev == 0 {
		return 0, 0, networkmsg.Error("pcap_settings", nil)
	}
	success = true
	return handle, windows.Handle(ev), nil
}

func openCapture(guid, hostMAC string, promisc bool) (*capture, error) {
	p, err := loadCaptureProcs()
	if err != nil {
		return nil, err
	}
	handle, ev, hostHandle, err := openCapturePair(p, guid, promisc)
	if err != nil {
		return nil, err
	}
	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_, _, _ = p.close.Call(handle)
		_, _, _ = p.close.Call(hostHandle)
		return nil, err
	}
	return &capture{
		procs:      p,
		handle:     handle,
		hostHandle: hostHandle,
		event:      ev,
		closeEvent: closeEv,
		guid:       guid,
		hostMAC:    hostMAC,
		promisc:    promisc,
	}, nil
}

// 两个句柄分别负责物理发送和宿主接收，模式不在逐包发送中切换，也不修改全局注册表。
// Npcap 1.83 起支持按句柄设置 SendToRx，较旧驱动会在创建通道时明确报错。
func openCapturePair(p *pcapProcs, guid string, promisc bool) (uintptr, windows.Handle, uintptr, error) {
	const sendToRX, sendToRXClear = 1 << 8, 1 << 9
	// vlan 会改变后续过滤条件的偏移量，帧内已有标签的分支必须放在最后。
	const filter = "arp or ip or ip6 or (ether proto 0x8100 and vlan 0 and (arp or ip or ip6))"
	handle, event, err := openCaptureHandle(p, guid, promisc, sendToRXClear, filter)
	if err != nil {
		return 0, 0, 0, err
	}
	// 注入句柄不重复捕获流量，物理出口仍只有一个收包队列。
	hostHandle, _, err := openCaptureHandle(p, guid, false, sendToRX, "len = 0")
	if err != nil {
		_, _, _ = p.close.Call(handle)
		return 0, 0, 0, err
	}
	return handle, event, hostHandle, nil
}

// wait 阻塞等待 Npcap 收包事件或关闭信号，等待期间不持有 c.mu，不阻塞出站发送。
func (c *capture) wait(ctx context.Context) error {
	c.mu.Lock()
	if c.closed || c.handle == 0 || c.event == 0 {
		c.mu.Unlock()
		return net.ErrClosed
	}
	handles := [2]windows.Handle{c.event, c.closeEvent}
	c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		if c.closeEvent != 0 {
			_ = windows.SetEvent(c.closeEvent)
		}
		c.mu.Unlock()
	})
	defer stop()

	// 1s 上限用于兜底检查上下文与网卡状态，正常收包由 pcap_getevent 零延迟唤醒。
	status, err := windows.WaitForMultipleObjects(handles[:], false, 1000)
	if err != nil {
		return err
	}
	if status == windows.WAIT_OBJECT_0+1 || ctx.Err() != nil {
		return net.ErrClosed
	}
	return nil
}

func (c *capture) read() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.handle == 0 {
		return nil, net.ErrClosed
	}
	var header *struct {
		Seconds      int32
		Microseconds int32
		Captured     uint32
		Original     uint32
	}
	var data *byte
	status, _, _ := c.procs.nextEx.Call(c.handle, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)))
	if int32(status) < 0 {
		return nil, networkmsg.Error("pcap_disconnected", nil)
	}
	if status == 0 {
		return nil, nil
	}
	if header == nil || data == nil || header.Captured < 14 || header.Captured > maxHostCaptureSize {
		return nil, nil
	}
	return append([]byte(nil), unsafe.Slice(data, int(header.Captured))...), nil
}

// Npcap pcap_send_queue; transmission with sync=0 ignores the timestamps.
type pcapSendQueue struct {
	maxLen uint32
	length uint32
	buffer *byte
}

// Windows pcap_pkthdr has two 32-bit timeval fields, caplen and len.
const packetHeaderSize = 16

func encodeSendQueue(buf []byte, packets [][]byte) []byte {
	buf = buf[:0]
	for _, frame := range packets {
		buf = binary.LittleEndian.AppendUint64(buf, 0)
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(frame)))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(frame)))
		buf = append(buf, frame...)
	}
	return buf
}

func (c *capture) writePackets(packets [][]byte) int {
	if len(packets) > 1 && c.procs.sendQueue != nil {
		c.mu.Lock()
		if !c.queueFailed && !c.closed && c.handle != 0 {
			defer c.mu.Unlock()
			c.queueBuf = encodeSendQueue(c.queueBuf, packets)
			n := c.procs.sendQueue(c.handle, c.queueBuf)
			if n == uint32(len(c.queueBuf)) {
				return len(packets)
			}
			// A short write may have injected a prefix. Never replay this batch.
			// Fall back for subsequent traffic on this handle only.
			c.queueFailed = true
			return completePackets(packets, n)
		}
		c.mu.Unlock()
	}
	sent := 0
	for _, frame := range packets {
		if c.writeTo(frame, false) == nil {
			sent++
		}
	}
	return sent
}

func completePackets(packets [][]byte, written uint32) int {
	for i, frame := range packets {
		size := uint32(packetHeaderSize + len(frame))
		if written < size {
			return i
		}
		written -= size
	}
	if written == 0 {
		return len(packets)
	}
	// An out-of-range result is not a valid completion count.
	return 0
}

func (c *capture) writeHost(frame []byte) error {
	return c.writeTo(frame, true)
}

func (c *capture) writeTo(frame []byte, host bool) error {
	if len(frame) < 14 || len(frame) > 65536 {
		return networkmsg.Error("frame_length", nil)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.handle == 0 {
		return net.ErrClosed
	}
	handle := c.handle
	if host {
		handle = c.hostHandle
	}
	if handle == 0 {
		return net.ErrClosed
	}
	if c.procs.sendPacket(handle, frame) < 0 {
		return networkmsg.Error("pcap_send", nil)
	}
	return nil
}

func (c *capture) signalClose() {
	c.mu.Lock()
	c.closed = true
	if c.closeEvent != 0 {
		_ = windows.SetEvent(c.closeEvent)
	}
	c.mu.Unlock()
}

func (c *capture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.closeEvent != 0 {
		_ = windows.SetEvent(c.closeEvent)
	}
	if c.handle != 0 {
		_, _, _ = c.procs.close.Call(c.handle)
		c.handle = 0
		c.event = 0
	}
	if c.hostHandle != 0 {
		_, _, _ = c.procs.close.Call(c.hostHandle)
		c.hostHandle = 0
	}
	if c.closeEvent != 0 {
		_ = windows.CloseHandle(c.closeEvent)
		c.closeEvent = 0
	}
}

// 网卡掉线再连接后重建捕获句柄，不重启网卡或修改宿主配置。
func (c *capture) reopen() error {
	handle, ev, hostHandle, err := openCapturePair(c.procs, c.guid, c.promisc)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		_, _, _ = c.procs.close.Call(handle)
		_, _, _ = c.procs.close.Call(hostHandle)
		return net.ErrClosed
	}
	if c.handle != 0 {
		_, _, _ = c.procs.close.Call(c.handle)
	}
	if c.hostHandle != 0 {
		_, _, _ = c.procs.close.Call(c.hostHandle)
	}
	c.handle = handle
	c.hostHandle = hostHandle
	c.queueFailed = false
	c.event = ev
	return nil
}
