//go:build windows

package webcam

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modOle32         = syscall.NewLazyDLL("ole32.dll")
	modMFPlat        = syscall.NewLazyDLL("mfplat.dll")
	modMF            = syscall.NewLazyDLL("mf.dll")
	modMFReadWrite   = syscall.NewLazyDLL("mfreadwrite.dll")
	modWindowscodecs = syscall.NewLazyDLL("windowscodecs.dll")

	procCoInitializeEx    = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize    = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance  = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree     = modOle32.NewProc("CoTaskMemFree")
	procCreateStreamHGlob = modOle32.NewProc("CreateStreamOnHGlobal")
	procGetHGlobalStream  = modOle32.NewProc("GetHGlobalFromStream")
	procMFStartup         = modMFPlat.NewProc("MFStartup")
	procMFShutdown        = modMFPlat.NewProc("MFShutdown")
	procMFCreateAttrs     = modMFPlat.NewProc("MFCreateAttributes")
	procMFCreateMediaType = modMFPlat.NewProc("MFCreateMediaType")
	procMFEnumDevSources  = modMF.NewProc("MFEnumDeviceSources")
	procMFCreateSrcReader = modMFReadWrite.NewProc("MFCreateSourceReaderFromMediaSource")
)

const (
	coinitMultithreaded = 0x0
	mfVersion           = 0x00020070
	mfStartupNoSocket   = 0x1
	mfFirstVideoStream  = 0xFFFFFFFC
	hrRPCChangedMode           = 0x80010106
	hrNoMoreTypes              = 0xC00D36B9
	hrAccessDenied      uint32 = 0x80070005
	hrDeviceInvalidated uint32 = 0xC00D3EA2
	mfStreamFlagTick           = 0x00000100
	mfStreamFlagEOS            = 0x00000002

	camCtrlExposure int32 = 4
	camCtrlFlagAuto int32 = 1
)

var (
	mfAvailOnce sync.Once
	mfAvailOK   bool
)

func mediaFoundationAvailable() bool {
	mfAvailOnce.Do(func() {
		procs := []*syscall.LazyProc{
			procCoInitializeEx,
			procCoUninitialize,
			procCoCreateInstance,
			procCoTaskMemFree,
			procCreateStreamHGlob,
			procGetHGlobalStream,
			procMFStartup,
			procMFShutdown,
			procMFCreateAttrs,
			procMFCreateMediaType,
			procMFEnumDevSources,
			procMFCreateSrcReader,
		}
		for _, p := range procs {
			if err := p.Find(); err != nil {
				mfAvailOK = false
				return
			}
		}
		if err := modWindowscodecs.Load(); err != nil {
			mfAvailOK = false
			return
		}
		mfAvailOK = true
	})
	return mfAvailOK
}

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	guidSourceType              = guid{0xc60ac5fe, 0x252a, 0x478f, [8]byte{0xa0, 0xef, 0xbc, 0x8f, 0xa5, 0xf7, 0xca, 0xd3}}
	guidSourceTypeVidCap        = guid{0x8ac3587a, 0x4ae7, 0x42d8, [8]byte{0x99, 0xe0, 0x0a, 0x60, 0x13, 0xee, 0xf9, 0x0f}}
	guidFriendlyName            = guid{0x60d0e559, 0x52f8, 0x4fa2, [8]byte{0xbb, 0xce, 0xac, 0xdb, 0x34, 0xa8, 0xec, 0x01}}
	guidSymbolicLink            = guid{0x58f0aad8, 0x22bf, 0x4f8a, [8]byte{0xbb, 0x3d, 0xd2, 0xc4, 0x97, 0x8c, 0x6e, 0x2f}}
	iidIMFMediaSource           = guid{0x279a808d, 0xaec7, 0x40c8, [8]byte{0x9c, 0x6b, 0xa6, 0xb4, 0x92, 0xc7, 0x8a, 0x66}}
	guidMTSubtype               = guid{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	guidMTFrameSize             = guid{0x1652c33d, 0xd6b2, 0x4012, [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	guidMTFrameRate             = guid{0xc459a2e8, 0x3d2c, 0x4e44, [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	guidVideoMJPG               = guid{0x47504a4d, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	guidVideoNV12               = guid{0x3231564e, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	guidVideoYUY2               = guid{0x32595559, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	guidSRDisableCameraPlugins          = guid{0x9d3365dd, 0x058f, 0x4cfb, [8]byte{0x9f, 0x97, 0xb3, 0x14, 0xcc, 0x99, 0xc8, 0xad}}
	guidSREnableVideoProcessing         = guid{0xfb394f3d, 0xccf1, 0x42ee, [8]byte{0xbb, 0xb3, 0xf9, 0xb8, 0x45, 0xd5, 0x68, 0x1d}}
	guidSREnableAdvancedVideoProcessing = guid{0x0f81da2c, 0xb537, 0x4672, [8]byte{0xa8, 0xb2, 0xa6, 0x81, 0xb1, 0x73, 0x07, 0xa3}}
	guidMFLowLatency            = guid{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	guidRWEnableHWTransforms    = guid{0xa634a91c, 0x822b, 0x41b9, [8]byte{0xa4, 0x94, 0x4d, 0xe4, 0x64, 0x36, 0x12, 0xb0}}
	guidMTMajorType             = guid{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	guidMediaTypeVideo          = guid{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	guidVideoRGB32              = guid{0x00000016, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	guidMTDefaultStride         = guid{0x644b4e48, 0x1e02, 0x4516, [8]byte{0xb0, 0xeb, 0xc0, 0x1c, 0xa9, 0xd4, 0x9a, 0xc6}}
	iidIAMCameraControl         = guid{0xC6E13370, 0x30AC, 0x11D0, [8]byte{0xA1, 0x8C, 0x00, 0xA0, 0xC9, 0x11, 0x89, 0x56}}
)

// comObj represents a typed COM interface pointer so vtable dispatch never
// converts uintptr back to unsafe.Pointer (keeping go vet clean).
type comObj struct {
	vtbl *[64]uintptr
}

func comCall(obj *comObj, slot int, args ...uintptr) uintptr {
	all := make([]uintptr, 1+len(args))
	all[0] = uintptr(unsafe.Pointer(obj))
	copy(all[1:], args)
	hr, _, _ := syscall.SyscallN(obj.vtbl[slot], all...)
	return hr
}

func comRelease(obj *comObj) {
	if obj == nil {
		return
	}
	_, _, _ = syscall.SyscallN(obj.vtbl[2], uintptr(unsafe.Pointer(obj)))
}

func checkHR(op string, hr uintptr) error {
	code := uint32(hr)
	if int32(code) < 0 {
		switch code {
		case hrAccessDenied:
			return fmt.Errorf("%s failed: camera access denied by Windows privacy settings (HRESULT 0x%08x)", op, code)
		case hrDeviceInvalidated:
			return fmt.Errorf("%s failed: camera was disconnected (HRESULT 0x%08x)", op, code)
		default:
			return fmt.Errorf("%s failed: HRESULT 0x%08x", op, code)
		}
	}
	return nil
}

func mfAttrSetGUID(attrs *comObj, key, val *guid) error {
	hr := comCall(attrs, 24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val)))
	return checkHR("IMFAttributes::SetGUID", hr)
}

func mfAttrSetUINT32(attrs *comObj, key *guid, val uint32) error {
	hr := comCall(attrs, 21, uintptr(unsafe.Pointer(key)), uintptr(val))
	return checkHR("IMFAttributes::SetUINT32", hr)
}

func mfAttrSetUINT64(attrs *comObj, key *guid, val uint64) error {
	hr := comCall(attrs, 22, uintptr(unsafe.Pointer(key)), uintptr(val))
	return checkHR("IMFAttributes::SetUINT64", hr)
}

func mfAttrGetUINT32(attrs *comObj, key *guid) (uint32, error) {
	var out uint32
	hr := comCall(attrs, 7, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&out)))
	return out, checkHR("IMFAttributes::GetUINT32", hr)
}

func mfAttrGetGUID(attrs *comObj, key *guid) (guid, error) {
	var out guid
	hr := comCall(attrs, 10, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&out)))
	return out, checkHR("IMFAttributes::GetGUID", hr)
}

func mfAttrGetUINT64(attrs *comObj, key *guid) (uint64, error) {
	var out uint64
	hr := comCall(attrs, 8, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&out)))
	return out, checkHR("IMFAttributes::GetUINT64", hr)
}

func mfAttrGetString(attrs *comObj, key *guid) string {
	var pwsz *uint16
	var cch uint32
	hr := comCall(attrs, 13, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&pwsz)), uintptr(unsafe.Pointer(&cch)))
	if int32(uint32(hr)) < 0 || pwsz == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pwsz)))
	return syscall.UTF16ToString(unsafe.Slice(pwsz, cch))
}

func initCOMAndMF() (func(), error) {
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	comInit := int32(uint32(hr)) >= 0
	if !comInit && uint32(hr) != hrRPCChangedMode {
		return nil, checkHR("CoInitializeEx", hr)
	}
	hr, _, _ = procMFStartup.Call(mfVersion, mfStartupNoSocket)
	if err := checkHR("MFStartup", hr); err != nil {
		if comInit {
			_, _, _ = procCoUninitialize.Call()
		}
		return nil, err
	}
	return func() {
		_, _, _ = procMFShutdown.Call()
		if comInit {
			_, _, _ = procCoUninitialize.Call()
		}
	}, nil
}

func createSourceReaderAttrs(disablePlugins, lowLatency, hwTransforms, videoProcessing, advancedVideoProcessing bool) (*comObj, error) {
	var attrs *comObj
	hr, _, _ := procMFCreateAttrs.Call(uintptr(unsafe.Pointer(&attrs)), 4)
	if err := checkHR("MFCreateAttributes", hr); err != nil {
		return nil, err
	}
	flags := []struct {
		on  bool
		key *guid
	}{
		{disablePlugins, &guidSRDisableCameraPlugins},
		{lowLatency, &guidMFLowLatency},
		{hwTransforms, &guidRWEnableHWTransforms},
		{videoProcessing && !advancedVideoProcessing, &guidSREnableVideoProcessing},
		{advancedVideoProcessing, &guidSREnableAdvancedVideoProcessing},
	}
	for _, f := range flags {
		if !f.on {
			continue
		}
		if err := mfAttrSetUINT32(attrs, f.key, 1); err != nil {
			comRelease(attrs)
			return nil, err
		}
	}
	return attrs, nil
}

// ensureAutoExposureOnStart reads IAMCameraControl::Get first and only
// switches Exposure back to Auto if the camera is stuck in Manual mode.
func ensureAutoExposureOnStart(mediaSource *comObj, logf func(string, ...any)) {
	var camCtrl *comObj
	hr := comCall(mediaSource, 0, uintptr(unsafe.Pointer(&iidIAMCameraControl)), uintptr(unsafe.Pointer(&camCtrl)))
	if int32(uint32(hr)) < 0 || camCtrl == nil {
		return
	}
	defer comRelease(camCtrl)

	var curVal, curFlags int32
	hrG := comCall(camCtrl, 5, uintptr(camCtrlExposure), uintptr(unsafe.Pointer(&curVal)), uintptr(unsafe.Pointer(&curFlags)))
	if int32(uint32(hrG)) >= 0 && curFlags == camCtrlFlagAuto {
		return
	}
	var cMin, cMax, cStep, cDef, cCaps int32
	hrR := comCall(camCtrl, 3, uintptr(camCtrlExposure),
		uintptr(unsafe.Pointer(&cMin)), uintptr(unsafe.Pointer(&cMax)),
		uintptr(unsafe.Pointer(&cStep)), uintptr(unsafe.Pointer(&cDef)),
		uintptr(unsafe.Pointer(&cCaps)))
	if int32(uint32(hrR)) < 0 || (cCaps&camCtrlFlagAuto) == 0 {
		return
	}
	hrS := comCall(camCtrl, 4, uintptr(camCtrlExposure), uintptr(uint32(cDef)), uintptr(camCtrlFlagAuto))
	if int32(uint32(hrS)) >= 0 && logf != nil {
		logf("webcam: exposure restored from flags=%d val=%d to Auto (def=%d)", curFlags, curVal, cDef)
	}
}
