//go:build windows

package packetbridge

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type capture struct {
	handle        uintptr
	mu            sync.Mutex
	guid, hostMAC string
}

var pcapLibrary struct {
	sync.Mutex
	dll *windows.DLL
}

func loadCaptureLibrary() (*windows.DLL, error) {
	pcapLibrary.Lock()
	defer pcapLibrary.Unlock()
	if pcapLibrary.dll == nil {
		path := filepath.Join(os.Getenv("SystemRoot"), "System32", "Npcap", "wpcap.dll")
		handle, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
		if err != nil {
			return nil, fmt.Errorf("独立出口需要安装 Npcap（当前未能加载其官方驱动库）")
		}
		pcapLibrary.dll = &windows.DLL{Name: path, Handle: handle}
	}
	return pcapLibrary.dll, nil
}

func Available() error { _, err := loadCaptureLibrary(); return err }

//go:uintptrescapes
func captureCall(name string, args ...uintptr) (uintptr, error) {
	dll, err := loadCaptureLibrary()
	if err != nil {
		return 0, err
	}
	proc, err := dll.FindProc(name)
	if err != nil {
		return 0, err
	}
	r, _, _ := proc.Call(args...)
	return r, nil
}

func openCapture(guid, hostMAC string) (*capture, error) {
	if _, err := windows.GUIDFromString(guid); err != nil {
		return nil, fmt.Errorf("出口网卡标识无效")
	}
	var message [256]byte
	device := append([]byte(`\Device\NPF_`+guid), 0)
	handle, err := captureCall("pcap_create", uintptr(unsafe.Pointer(&device[0])), uintptr(unsafe.Pointer(&message[0])))
	if err != nil {
		return nil, err
	}
	if handle == 0 {
		return nil, fmt.Errorf("无法打开所选出口的 Npcap 接口")
	}
	c := &capture{handle: handle, guid: guid, hostMAC: hostMAC}
	success := false
	defer func() {
		if !success {
			c.close()
		}
	}()
	for _, setting := range []struct {
		name  string
		value uintptr
	}{{"pcap_set_snaplen", 65536}, {"pcap_set_promisc", 0}, {"pcap_set_immediate_mode", 1}, {"pcap_set_timeout", 50}} {
		status, err := captureCall(setting.name, handle, setting.value)
		if err != nil || int32(status) < 0 {
			return nil, fmt.Errorf("设置独立出口抓发参数失败")
		}
	}
	status, err := captureCall("pcap_activate", handle)
	if err != nil || int32(status) < 0 {
		return nil, fmt.Errorf("激活所选出口失败；请确认 Npcap 已启用且网卡已连接")
	}
	link, _ := captureCall("pcap_datalink", handle)
	if link != 1 {
		return nil, fmt.Errorf("所选出口不是 Npcap 以太网兼容模式")
	}
	var program struct {
		Length       uint32
		_            uint32
		Instructions uintptr
	}
	filter := append([]byte("not ether src "+hostMAC+" and (arp or ip or ip6)"), 0)
	status, err = captureCall("pcap_compile", handle, uintptr(unsafe.Pointer(&program)), uintptr(unsafe.Pointer(&filter[0])), 1, 0xffffffff)
	if err != nil || int32(status) < 0 {
		return nil, fmt.Errorf("编译出口收包过滤条件失败")
	}
	defer captureCall("pcap_freecode", uintptr(unsafe.Pointer(&program)))
	status, err = captureCall("pcap_setfilter", handle, uintptr(unsafe.Pointer(&program)))
	if err != nil || int32(status) < 0 {
		return nil, fmt.Errorf("配置出口收包过滤条件失败")
	}
	status, err = captureCall("pcap_setnonblock", handle, 1, uintptr(unsafe.Pointer(&message[0])))
	if err != nil || int32(status) < 0 {
		return nil, fmt.Errorf("启用出口非阻塞收包失败")
	}
	success = true
	return c, nil
}

func (c *capture) read() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var header *struct {
		Seconds      int32
		Microseconds int32
		Captured     uint32
		Original     uint32
	}
	var data *byte
	status, err := captureCall("pcap_next_ex", c.handle, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)))
	if err != nil {
		return nil, err
	}
	if int32(status) < 0 {
		return nil, fmt.Errorf("出口收包接口已断开")
	}
	if status == 0 {
		return nil, nil
	}
	if header == nil || data == nil || header.Captured < 14 || header.Captured > 65536 {
		return nil, nil
	}
	return append([]byte(nil), unsafe.Slice(data, int(header.Captured))...), nil
}

func (c *capture) write(frame []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(frame) < 14 || len(frame) > 65536 {
		return fmt.Errorf("以太网帧长度无效")
	}
	status, err := captureCall("pcap_sendpacket", c.handle, uintptr(unsafe.Pointer(&frame[0])), uintptr(len(frame)))
	if err != nil || int32(status) < 0 {
		return fmt.Errorf("所选出口发送失败")
	}
	return nil
}

func (c *capture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle != 0 {
		_, _ = captureCall("pcap_close", c.handle)
		c.handle = 0
	}
}

// 网卡掉线再连接后重建捕获句柄，不重启网卡或修改宿主配置。
func (c *capture) reopen() error {
	replacement, err := openCapture(c.guid, c.hostMAC)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle != 0 {
		_, _ = captureCall("pcap_close", c.handle)
	}
	c.handle = replacement.handle
	return nil
}
