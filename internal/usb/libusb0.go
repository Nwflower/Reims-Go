//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"fmt"
	"runtime"
	"sync"

	"golang.org/x/sys/windows"
)

// libusb0 is one device through libusb-win32's driver, libusb0.sys, which names
// each device it is attached to \\.\libusb0-NNNN. The requests are those of its
// driver_api.h (release 1.4.0.2): a libusb_request of 24 packed bytes (a
// timeout, then a union) as the input of a DeviceIoControl, and the data as its
// output buffer. In filter mode the driver sends every request straight to the
// device's PDO, so it knows no pipe until it has selected a configuration
// itself (SetConfiguration).
type libusb0 struct {
	handle     windows.Handle
	path       string
	overlapped bool

	mu     sync.Mutex
	closed bool
}

const (
	libusbRequestLength = 24

	methodBuffered  = 0
	methodInDirect  = 1
	methodOutDirect = 2

	libusbFuncSetConfiguration = 0x801
	libusbFuncGetConfiguration = 0x802
	libusbFuncSetInterface     = 0x803
	libusbFuncGetDescriptor    = 0x809
	libusbFuncBulkWrite        = 0x80A
	libusbFuncBulkRead         = 0x80B
	libusbFuncResetEndpoint    = 0x80E
	libusbFuncClaimInterface   = 0x815
	libusbFuncReleaseInterface = 0x816
	libusbFuncGetDevicePath    = 0x8FF
	libusbFuncControlWrite     = 0x90A
	libusbFuncControlRead      = 0x90B
)

// libusbCode builds the IOCTL a libusb0 request is sent with.
func libusbCode(function, method int) uint32 {
	return uint32(0x22)<<16 | uint32(function)<<2 | uint32(method)
}

// libusbRequest builds a libusb_request: a timeout, then the union's fields.
//
// The request is 24 bytes: four of timeout and five fields. A sixth field would
// be written past its end, so it is a programming error and panics here rather
// than corrupting whatever follows the buffer.
func libusbRequest(timeout int, fields ...uint32) []byte {
	if len(fields) > (libusbRequestLength-4)/4 {
		panic("usb: a libusb_request holds at most 5 fields")
	}
	r := make([]byte, libusbRequestLength)
	putU32(r, 0, uint32(timeout))
	for i, f := range fields {
		putU32(r, 4+4*i, f)
	}
	return r
}

// openLibusb0 opens one libusb0 device. The transfers of a device the guest is
// given are overlapped, so that those of several endpoints are in flight
// together and those of one endpoint reach the device in the order they were
// started.
func openLibusb0(path string, overlapped bool) (*libusb0, error) {
	const (
		genericRead  = 0x80000000
		genericWrite = 0x40000000
		openExisting = 3
		fileOverlap  = 0x40000000
	)
	flags := uint32(0)
	if overlapped {
		flags = fileOverlap
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, genericRead|genericWrite, 0, nil, openExisting, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &libusb0{handle: h, path: path, overlapped: overlapped}, nil
}

// instanceID reads the Windows instance ID of the device behind this handle.
// libusb0 names the device's registry key; the instance ID is the part between
// Enum and Device Parameters. Two devices of the same model are told apart by it.
func (d *libusb0) instanceID() string {
	buf := make([]byte, 512)
	n, err := d.call(libusbCode(libusbFuncGetDevicePath, methodBuffered), libusbRequest(1000), buf)
	if err != nil || n <= 0 {
		return ""
	}
	text := string(buf[:n])
	return between(text, `\Enum\`, `\Device Parameters`)
}

func between(text, from, to string) string {
	at := indexFold(text, from)
	if at < 0 {
		return ""
	}
	rest := text[at+len(from):]
	end := lastIndexFold(rest, to)
	if end < 0 {
		return ""
	}
	return rest[:end]
}

// descriptor runs a standard GET_DESCRIPTOR to the device.
func (d *libusb0) descriptor(typ, index byte, length int) ([]byte, error) {
	buf := make([]byte, length)
	n, err := d.call(libusbCode(libusbFuncGetDescriptor, methodBuffered),
		libusbRequest(5000, uint32(typ), uint32(index), 0, 0), buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// getConfiguration asks the device for its configuration number.
func (d *libusb0) getConfiguration() (byte, error) {
	buf := make([]byte, 1)
	n, err := d.call(libusbCode(libusbFuncGetConfiguration, methodBuffered), libusbRequest(5000), buf)
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, nil
	}
	return buf[0], nil
}

func (d *libusb0) setConfiguration(value byte) error {
	_, err := d.call(libusbCode(libusbFuncSetConfiguration, methodBuffered), libusbRequest(5000, uint32(value)), nil)
	return err
}

func (d *libusb0) claimInterface(number byte) error {
	_, err := d.call(libusbCode(libusbFuncClaimInterface, methodBuffered), libusbRequest(5000, uint32(number)), nil)
	return err
}

func (d *libusb0) releaseInterface(number byte) error {
	_, err := d.call(libusbCode(libusbFuncReleaseInterface, methodBuffered), libusbRequest(5000, uint32(number)), nil)
	return err
}

func (d *libusb0) resetEndpoint(endpoint byte) error {
	_, err := d.call(libusbCode(libusbFuncResetEndpoint, methodBuffered), libusbRequest(5000, uint32(endpoint)), nil)
	return err
}

// call runs one DeviceIoControl and waits for it: the bytes moved.
func (d *libusb0) call(code uint32, request, data []byte) (int, error) {
	if len(data) == 0 {
		return d.callRaw(code, request, nil)
	}
	return d.callRaw(code, request, data)
}

func (d *libusb0) callRaw(code uint32, request, data []byte) (int, error) {
	var ov windows.Overlapped
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	ov.HEvent = event

	var done uint32
	err = windows.DeviceIoControl(d.handle, code, bytePtr(request), uint32(len(request)),
		bytePtr(data), uint32(len(data)), &done, &ov)
	if err == windows.ERROR_IO_PENDING {
		if _, werr := windows.WaitForSingleObject(event, windows.INFINITE); werr != nil {
			return 0, werr
		}
		err = windows.GetOverlappedResult(d.handle, &ov, &done, false)
	}
	runtime.KeepAlive(request)
	runtime.KeepAlive(data)
	if err != nil {
		return 0, err
	}
	return int(done), nil
}

// submit hands one DeviceIoControl to the driver and answers when it completes.
// The request and the buffer stay alive until then.
func (d *libusb0) submit(code uint32, request, data []byte) *usbIO {
	ch := make(chan usbResult, 1)
	ov := &windows.Overlapped{}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		ch <- usbResult{Status: statusIOError}
		close(ch)
		return &usbIO{result: ch}
	}
	ov.HEvent = event

	var done uint32
	err = windows.DeviceIoControl(d.handle, code, bytePtr(request), uint32(len(request)),
		bytePtr(data), uint32(len(data)), &done, ov)
	switch {
	case err == nil:
		// Finished before it was handed back: no completion will be queued.
		windows.CloseHandle(event)
		ch <- usbResult{Status: statusSuccess, Length: int(done)}
		close(ch)
		return &usbIO{result: ch}
	case !errors.Is(err, windows.ERROR_IO_PENDING):
		windows.CloseHandle(event)
		ch <- usbResult{Status: statusOf(err)}
		close(ch)
		return &usbIO{result: ch}
	}

	go func() {
		defer windows.CloseHandle(event)
		_, werr := windows.WaitForSingleObject(event, windows.INFINITE)
		var moved uint32
		if werr == nil {
			werr = windows.GetOverlappedResult(d.handle, ov, &moved, false)
		}
		runtime.KeepAlive(request)
		runtime.KeepAlive(data)
		res := usbResult{Status: statusSuccess, Length: int(moved)}
		if werr != nil {
			res = usbResult{Status: statusOf(werr)}
			if errors.Is(werr, windows.ERROR_OPERATION_ABORTED) {
				res.Status = statusCancelled
			}
		}
		ch <- res
		close(ch)
	}()

	return &usbIO{result: ch, cancel: func() { _ = windows.CancelIoEx(d.handle, ov) }}
}

func (d *libusb0) close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.mu.Unlock()
	_ = windows.CancelIoEx(d.handle, nil)
	_ = windows.CloseHandle(d.handle)
}

func bytePtr(b []byte) *byte {
	if len(b) == 0 {
		return nil
	}
	return &b[0]
}

// libusb0Paths lists the device paths libusb0 has, as they can be opened.
func libusb0Paths() []string {
	var out []string
	for i := 1; i < 256; i++ {
		path := fmt.Sprintf(`\\.\libusb0-%04d`, i)
		d, err := openLibusb0(path, false)
		if err != nil {
			continue
		}
		d.close()
		out = append(out, path)
	}
	return out
}

// libusb0PathOf is the path of the libusb0 device for a Windows instance ID, or
// "" while libusb0 has none.
func libusb0PathOf(instanceID string) string {
	if instanceID == "" {
		return ""
	}
	for _, path := range libusb0Paths() {
		d, err := openLibusb0(path, false)
		if err != nil {
			continue
		}
		id := d.instanceID()
		d.close()
		if equalFold(id, instanceID) {
			return path
		}
	}
	return ""
}
