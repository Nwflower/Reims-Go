//go:build windows

package usbredir

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modSetupAPI = windows.NewLazySystemDLL("setupapi.dll")
	modHID      = windows.NewLazySystemDLL("hid.dll")

	procSetupDiGetClassDevsW             = modSetupAPI.NewProc("SetupDiGetClassDevsW")
	procSetupDiDestroyDeviceInfoList     = modSetupAPI.NewProc("SetupDiDestroyDeviceInfoList")
	procSetupDiEnumDeviceInterfaces      = modSetupAPI.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInterfaceDetailW = modSetupAPI.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procSetupDiGetDeviceRegistryPropW    = modSetupAPI.NewProc("SetupDiGetDeviceRegistryPropertyW")

	procHidDGetHidGuid            = modHID.NewProc("HidD_GetHidGuid")
	procHidDGetPreparsedData      = modHID.NewProc("HidD_GetPreparsedData")
	procHidDFreePreparsedData     = modHID.NewProc("HidD_FreePreparsedData")
	procHidPGetCaps               = modHID.NewProc("HidP_GetCaps")
	procHidDGetManufacturerString = modHID.NewProc("HidD_GetManufacturerString")
	procHidDGetProductString      = modHID.NewProc("HidD_GetProductString")
	procHidDGetSerialNumberString = modHID.NewProc("HidD_GetSerialNumberString")
)

const (
	digcfPresent         = 0x00000002
	digcfDeviceInterface = 0x00000010
	spdrpHardwareID      = 0x00000001
	hidpStatusSuccess    = 0x00110000
	defaultReportLen     = 65
)

type spDevInfoData struct {
	cbSize    uint32
	classGUID windows.GUID
	devInst   uint32
	reserved  uintptr
}

type spDeviceInterfaceData struct {
	cbSize             uint32
	interfaceClassGUID windows.GUID
	flags              uint32
	reserved           uintptr
}

type hidpCaps struct {
	usage                     uint16
	usagePage                 uint16
	inputReportByteLength     uint16
	outputReportByteLength    uint16
	featureReportByteLength   uint16
	reserved                  [17]uint16
	numberLinkCollectionNodes uint16
	numberInputButtonCaps     uint16
	numberInputValueCaps      uint16
	numberInputDataIndices    uint16
	numberOutputButtonCaps    uint16
	numberOutputValueCaps     uint16
	numberOutputDataIndices   uint16
	numberFeatureButtonCaps   uint16
	numberFeatureValueCaps    uint16
	numberFeatureDataIndices  uint16
}

// EnumerateFIDO discovers connected Windows HID interfaces with FIDO2 Usage Page 0xF1D0.
// If filter is non-nil, only devices matching that VID/PID are returned.
func EnumerateFIDO(filter *USBID) ([]Candidate, error) {
	var hidGUID windows.GUID
	procHidDGetHidGuid.Call(uintptr(unsafe.Pointer(&hidGUID)))

	hDevInfo, _, err := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&hidGUID)), 0, 0, digcfPresent|digcfDeviceInterface,
	)
	if hDevInfo == uintptr(windows.InvalidHandle) {
		return nil, fmt.Errorf("SetupDiGetClassDevsW: %w", err)
	}
	defer procSetupDiDestroyDeviceInfoList.Call(hDevInfo)

	var results []Candidate
	for idx := uint32(0); ; idx++ {
		var iface spDeviceInterfaceData
		iface.cbSize = uint32(unsafe.Sizeof(iface))
		ok, _, _ := procSetupDiEnumDeviceInterfaces.Call(
			hDevInfo, 0, uintptr(unsafe.Pointer(&hidGUID)), uintptr(idx), uintptr(unsafe.Pointer(&iface)),
		)
		if ok == 0 {
			break
		}
		if cand, matched := inspectHIDInterface(hDevInfo, &iface, filter); matched {
			results = append(results, cand)
		}
	}
	return results, nil
}

func inspectHIDInterface(hDevInfo uintptr, iface *spDeviceInterfaceData, filter *USBID) (Candidate, bool) {
	var reqSize uint32
	procSetupDiGetDeviceInterfaceDetailW.Call(
		hDevInfo, uintptr(unsafe.Pointer(iface)), 0, 0, uintptr(unsafe.Pointer(&reqSize)), 0,
	)
	if reqSize <= 8 {
		return Candidate{}, false
	}

	buf := make([]byte, reqSize)
	// SP_DEVICE_INTERFACE_DETAIL_DATA_W.cbSize is 8 on amd64/arm64, 6 on 386.
	cbSize := uint32(6)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		cbSize = 8
	}
	*(*uint32)(unsafe.Pointer(&buf[0])) = cbSize

	var devInfo spDevInfoData
	devInfo.cbSize = uint32(unsafe.Sizeof(devInfo))
	ok, _, _ := procSetupDiGetDeviceInterfaceDetailW.Call(
		hDevInfo, uintptr(unsafe.Pointer(iface)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(reqSize), 0, uintptr(unsafe.Pointer(&devInfo)),
	)
	if ok == 0 {
		return Candidate{}, false
	}

	path := decodeUTF16Z(buf[4:])
	if path == "" {
		return Candidate{}, false
	}
	id, okID := ParseUSBID(path)
	if !okID {
		return Candidate{}, false
	}
	if filter != nil && id != *filter {
		return Candidate{}, false
	}

	hwIDs := readDeviceMultiSZ(hDevInfo, &devInfo, spdrpHardwareID)
	isFIDOByHWID := false
	for _, h := range hwIDs {
		if strings.Contains(strings.ToUpper(h), "UP:F1D0") {
			isFIDOByHWID = true
			break
		}
	}

	if h, err := openHIDPath(path, 0, 0); err == nil {
		defer windows.CloseHandle(h)
		if caps, okCaps := queryHIDCaps(h); okCaps {
			if caps.usagePage != FIDOUsagePage {
				return Candidate{}, false
			}
			return Candidate{
				DevicePath:         path,
				VendorID:           id.VendorID,
				ProductID:          id.ProductID,
				UsagePage:          caps.usagePage,
				Usage:              caps.usage,
				InputReportLength:  max(defaultReportLen, int(caps.inputReportByteLength)),
				OutputReportLength: max(defaultReportLen, int(caps.outputReportByteLength)),
				Product:            readHIDString(h, procHidDGetProductString),
			}, true
		}
	}

	if !isFIDOByHWID {
		return Candidate{}, false
	}
	return Candidate{
		DevicePath:         path,
		VendorID:           id.VendorID,
		ProductID:          id.ProductID,
		UsagePage:          FIDOUsagePage,
		Usage:              0x0001,
		InputReportLength:  defaultReportLen,
		OutputReportLength: defaultReportLen,
	}, true
}

// OpenFIDO opens a physical FIDO2 security key purely via Windows' standard
// inbox HID stack (overlapped I/O). If filter is nil, the first discovered FIDO2 key is opened.
func OpenFIDO(filter *USBID) (PacketTransport, error) {
	cands, err := EnumerateFIDO(filter)
	if err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		if filter != nil {
			return nil, fmt.Errorf("%w (%s)", ErrDeviceNotFound, filter.String())
		}
		return nil, ErrDeviceNotFound
	}
	if filter == nil && len(cands) > 1 {
		var ids []string
		for _, cand := range cands {
			ids = append(ids, cand.ID().String())
		}
		return nil, fmt.Errorf("multiple FIDO2 security keys detected (%s); specify --vid and --pid", strings.Join(ids, ", "))
	}

	c := cands[0]
	handle, err := openHIDPath(c.DevicePath, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_FLAG_OVERLAPPED)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, fmt.Errorf("%w: %v", ErrAccessDenied, err)
		}
		return nil, fmt.Errorf("open FIDO2 HID device %s: %w", c.ID(), err)
	}

	mfg := readHIDString(handle, procHidDGetManufacturerString)
	if mfg == "" {
		mfg = "FIDO"
	}
	prod := readHIDString(handle, procHidDGetProductString)
	if prod == "" {
		prod = "FIDO2 Security Key"
	}
	serial := readHIDString(handle, procHidDGetSerialNumberString)
	if serial == "" {
		serial = "00000001"
	}

	return &winFIDOTransport{
		handle:       handle,
		vid:          c.VendorID,
		pid:          c.ProductID,
		manufacturer: mfg,
		product:      prod,
		serial:       serial,
		inLen:        max(defaultReportLen, c.InputReportLength),
		outLen:       max(defaultReportLen, c.OutputReportLength),
	}, nil
}

type winFIDOTransport struct {
	handle       windows.Handle
	vid          uint16
	pid          uint16
	manufacturer string
	product      string
	serial       string
	inLen        int
	outLen       int
	writeMu      sync.Mutex
	closed       atomic.Bool
}

func (t *winFIDOTransport) VendorID() uint16     { return t.vid }
func (t *winFIDOTransport) ProductID() uint16    { return t.pid }
func (t *winFIDOTransport) Manufacturer() string { return t.manufacturer }
func (t *winFIDOTransport) Product() string      { return t.product }
func (t *winFIDOTransport) SerialNumber() string { return t.serial }

func (t *winFIDOTransport) ReadPacket(ctx context.Context, dst []byte) (int, error) {
	if t.closed.Load() {
		return 0, windows.ERROR_INVALID_HANDLE
	}
	raw := make([]byte, t.inLen)
	n, err := overlappedIO(ctx, t.handle, raw, true)
	if err != nil {
		return 0, err
	}
	if n <= 1 {
		return 0, nil
	}
	copied := copy(dst, raw[1:n])
	return copied, nil
}

func (t *winFIDOTransport) WritePacket(ctx context.Context, packet []byte) error {
	if t.closed.Load() {
		return windows.ERROR_INVALID_HANDLE
	}
	raw := make([]byte, t.outLen)
	raw[0] = 0x00 // HID Report ID 0
	copy(raw[1:], packet)

	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_, err := overlappedIO(ctx, t.handle, raw, false)
	return err
}

func (t *winFIDOTransport) Close() error {
	if t.closed.Swap(true) {
		return nil
	}
	_ = windows.CancelIoEx(t.handle, nil)
	return windows.CloseHandle(t.handle)
}

func overlappedIO(ctx context.Context, h windows.Handle, buf []byte, isRead bool) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// Keep buf reachable until overlapped kernel I/O finishes or is cancelled.
	defer runtime.KeepAlive(buf)
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)

	ov := windows.Overlapped{HEvent: ev}
	var done uint32
	if isRead {
		err = windows.ReadFile(h, buf, &done, &ov)
	} else {
		err = windows.WriteFile(h, buf, &done, &ov)
	}
	if err == nil {
		return int(done), nil
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = windows.CancelIoEx(h, &ov)
	})
	defer stopCancel()

	if _, werr := windows.WaitForSingleObject(ev, windows.INFINITE); werr != nil {
		return 0, werr
	}
	if err := windows.GetOverlappedResult(h, &ov, &done, false); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, err
	}
	return int(done), nil
}

func openHIDPath(path string, access, flags uint32) (windows.Handle, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(
		p16, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, flags, 0,
	)
}

func queryHIDCaps(h windows.Handle) (hidpCaps, bool) {
	var preparsed uintptr
	ok, _, _ := procHidDGetPreparsedData.Call(uintptr(h), uintptr(unsafe.Pointer(&preparsed)))
	if ok == 0 || preparsed == 0 {
		return hidpCaps{}, false
	}
	defer procHidDFreePreparsedData.Call(preparsed)

	var caps hidpCaps
	st, _, _ := procHidPGetCaps.Call(preparsed, uintptr(unsafe.Pointer(&caps)))
	return caps, uint32(st) == hidpStatusSuccess
}

func readHIDString(h windows.Handle, proc *windows.LazyProc) string {
	buf := make([]byte, 256)
	ok, _, _ := proc.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ok == 0 {
		return ""
	}
	return strings.TrimSpace(decodeUTF16Z(buf))
}

func readDeviceMultiSZ(hDevInfo uintptr, devInfo *spDevInfoData, prop uint32) []string {
	buf := make([]byte, 2048)
	var req uint32
	ok, _, _ := procSetupDiGetDeviceRegistryPropW.Call(
		hDevInfo, uintptr(unsafe.Pointer(devInfo)), uintptr(prop), 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&req)),
	)
	if ok == 0 || req < 2 {
		return nil
	}
	n := min(int(req), len(buf)) / 2
	u16 := make([]uint16, n)
	for i := range n {
		u16[i] = uint16(buf[i*2]) | uint16(buf[i*2+1])<<8
	}
	var out []string
	start := 0
	for i, ch := range u16 {
		if ch == 0 {
			if i > start {
				out = append(out, windows.UTF16ToString(u16[start:i]))
			}
			start = i + 1
		}
	}
	return out
}

func decodeUTF16Z(b []byte) string {
	u16 := make([]uint16, len(b)/2)
	for i := range u16 {
		u16[i] = uint16(b[i*2]) | uint16(b[i*2+1])<<8
		if u16[i] == 0 {
			return windows.UTF16ToString(u16[:i])
		}
	}
	return windows.UTF16ToString(u16)
}
