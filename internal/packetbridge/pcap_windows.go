//go:build windows

package packetbridge

import (
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/networkmsg"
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
			return nil, networkmsg.Error("npcap_missing", nil)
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
		return nil, networkmsg.Error("adapter_guid_invalid", nil)
	}
	var message [256]byte
	device := append([]byte(`\Device\NPF_`+guid), 0)
	handle, err := captureCall("pcap_create", uintptr(unsafe.Pointer(&device[0])), uintptr(unsafe.Pointer(&message[0])))
	if err != nil {
		return nil, err
	}
	if handle == 0 {
		return nil, networkmsg.Error("pcap_open", nil)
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
			return nil, networkmsg.Error("pcap_settings", nil)
		}
	}
	status, err := captureCall("pcap_activate", handle)
	if err != nil || int32(status) < 0 {
		return nil, networkmsg.Error("pcap_activate", nil)
	}
	link, _ := captureCall("pcap_datalink", handle)
	if link != 1 {
		return nil, networkmsg.Error("pcap_link_type", nil)
	}
	var program struct {
		Length       uint32
		_            uint32
		Instructions uintptr
	}
	filter := append([]byte("not ether src "+hostMAC+" and (arp or ip or ip6)"), 0)
	status, err = captureCall("pcap_compile", handle, uintptr(unsafe.Pointer(&program)), uintptr(unsafe.Pointer(&filter[0])), 1, 0xffffffff)
	if err != nil || int32(status) < 0 {
		return nil, networkmsg.Error("pcap_filter_compile", nil)
	}
	defer captureCall("pcap_freecode", uintptr(unsafe.Pointer(&program)))
	status, err = captureCall("pcap_setfilter", handle, uintptr(unsafe.Pointer(&program)))
	if err != nil || int32(status) < 0 {
		return nil, networkmsg.Error("pcap_filter_apply", nil)
	}
	status, err = captureCall("pcap_setnonblock", handle, 1, uintptr(unsafe.Pointer(&message[0])))
	if err != nil || int32(status) < 0 {
		return nil, networkmsg.Error("pcap_nonblock", nil)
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
		return nil, networkmsg.Error("pcap_disconnected", nil)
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
		return networkmsg.Error("frame_length", nil)
	}
	status, err := captureCall("pcap_sendpacket", c.handle, uintptr(unsafe.Pointer(&frame[0])), uintptr(len(frame)))
	if err != nil || int32(status) < 0 {
		return networkmsg.Error("pcap_send", nil)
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
