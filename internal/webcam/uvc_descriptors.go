package webcam

import (
	"encoding/binary"
	"sync"
	"unicode/utf16"
)

const (
	cameraVID uint16 = 0x1209
	cameraPID uint16 = 0x7267
	cameraBCD uint16 = 0x0100

	bulkEPAddr uint8  = 0x81
	bulkMaxPkt uint16 = 512
	bulkMaxXfr uint32 = 16384

	usbReqGetStatus        uint8 = 0x00
	usbReqClearFeature     uint8 = 0x01
	usbReqGetDescriptor    uint8 = 0x06
	usbReqGetConfiguration uint8 = 0x08
	usbReqSetConfiguration uint8 = 0x09
	usbReqGetInterface     uint8 = 0x0A
	usbReqSetInterface     uint8 = 0x0B

	descDevice          uint8 = 0x01
	descConfiguration   uint8 = 0x02
	descString          uint8 = 0x03
	descDeviceQualifier uint8 = 0x06

	uvcSetCur uint8 = 0x01
	uvcGetCur uint8 = 0x81
	uvcGetMin uint8 = 0x82
	uvcGetMax uint8 = 0x83
	uvcGetRes uint8 = 0x84
	uvcGetLen uint8 = 0x85
	uvcGetInf uint8 = 0x86
	uvcGetDef uint8 = 0x87

	vcRequestErrorCode uint8 = 0x02
	vsProbeControl     uint8 = 0x01
	vsCommitControl    uint8 = 0x02

	uvcInterval30FPS uint32 = 333333 // 100 ns units
)

// ControlRequest mirrors usb_redir_control_packet_header plus OUT data.
type ControlRequest struct {
	Endpoint    uint8
	Request     uint8
	RequestType uint8
	Value       uint16
	Index       uint16
	Length      uint16
	Data        []byte
}

// UVCDevice holds USB/UVC 1.00 Bulk configuration state and builds descriptors.
type UVCDevice struct {
	logf func(string, ...any)

	mu          sync.Mutex
	config      uint8
	altIntf1    uint8
	frameIndex  uint8
	lastVCError uint8
}

// NewUVCDevice creates a UVC 1.00 Bulk device defaulting to 1280x720@30 MJPEG.
func NewUVCDevice(logf func(string, ...any)) *UVCDevice {
	return &UVCDevice{logf: logf, frameIndex: 1}
}

// Reset restores default configuration and frame selection.
func (d *UVCDevice) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.config = 0
	d.altIntf1 = 0
	d.frameIndex = 1
	d.lastVCError = 0
}

// SetConfiguration updates the active USB configuration value.
func (d *UVCDevice) SetConfiguration(cfg uint8) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.config = cfg
}

// GetConfiguration returns the active USB configuration value.
func (d *UVCDevice) GetConfiguration() uint8 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.config
}

// SetAltSetting stores the alternate setting for interface 1.
func (d *UVCDevice) SetAltSetting(intf, alt uint8) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if intf == 1 {
		d.altIntf1 = alt
	}
}

// GetAltSetting returns the alternate setting for intf.
func (d *UVCDevice) GetAltSetting(intf uint8) uint8 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if intf == 1 {
		return d.altIntf1
	}
	return 0
}

// SelectedFrameIndex returns the negotiated MJPEG frame index (1=720p, 2=480p).
func (d *UVCDevice) SelectedFrameIndex() uint8 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.frameIndex == 2 {
		return 2
	}
	return 1
}

// HandleControl processes standard USB and UVC class control requests.
func (d *UVCDevice) HandleControl(req ControlRequest) ([]byte, uint8) {
	reqType := req.RequestType & 0x60
	if reqType == 0x00 {
		return d.handleStandard(req)
	}
	if reqType == 0x20 {
		return d.handleClass(req)
	}
	return nil, statusStall
}

func (d *UVCDevice) handleStandard(req ControlRequest) ([]byte, uint8) {
	switch req.Request {
	case usbReqGetDescriptor:
		descType := uint8(req.Value >> 8)
		descIdx := uint8(req.Value & 0xFF)
		switch descType {
		case descDevice:
			return d.DeviceDescriptor(), statusSuccess
		case descConfiguration:
			return d.ConfigDescriptor(), statusSuccess
		case descString:
			if s, ok := d.StringDescriptor(descIdx); ok {
				return s, statusSuccess
			}
			return nil, statusStall
		case descDeviceQualifier:
			return d.DeviceQualifierDescriptor(), statusSuccess
		default:
			return nil, statusStall
		}
	case usbReqGetStatus:
		return []byte{0, 0}, statusSuccess
	case usbReqClearFeature:
		return nil, statusSuccess
	case usbReqSetConfiguration:
		d.SetConfiguration(uint8(req.Value & 0xFF))
		return nil, statusSuccess
	case usbReqGetConfiguration:
		return []byte{d.GetConfiguration()}, statusSuccess
	case usbReqSetInterface:
		d.SetAltSetting(uint8(req.Index&0xFF), uint8(req.Value&0xFF))
		return nil, statusSuccess
	case usbReqGetInterface:
		return []byte{d.GetAltSetting(uint8(req.Index & 0xFF))}, statusSuccess
	default:
		return nil, statusStall
	}
}

func (d *UVCDevice) handleClass(req ControlRequest) ([]byte, uint8) {
	intf := uint8(req.Index & 0xFF)
	unitID := uint8(req.Index >> 8)
	cs := uint8(req.Value >> 8)

	if intf == 0 {
		if unitID == 0 && cs == vcRequestErrorCode && req.Request == uvcGetCur {
			d.mu.Lock()
			e := d.lastVCError
			d.mu.Unlock()
			return []byte{e}, statusSuccess
		}
		if req.Request == uvcGetInf {
			return []byte{0}, statusSuccess
		}
		d.mu.Lock()
		d.lastVCError = 0x06 // Invalid Control
		d.mu.Unlock()
		return nil, statusStall
	}

	if intf == 1 && (cs == vsProbeControl || cs == vsCommitControl) {
		switch req.Request {
		case uvcSetCur:
			if len(req.Data) >= 4 {
				fi := req.Data[3]
				if fi != 1 && fi != 2 {
					fi = 1
				}
				d.mu.Lock()
				d.frameIndex = fi
				d.mu.Unlock()
				if d.logf != nil {
					ctrlName := "PROBE"
					if cs == vsCommitControl {
						ctrlName = "COMMIT"
					}
					d.logf("webcam: VS_%s SET_CUR fmt=%d frame=%d (%dx%d)",
						ctrlName, req.Data[2], fi, frameWidth(fi), frameHeight(fi))
				}
			}
			return nil, statusSuccess
		case uvcGetCur, uvcGetMin, uvcGetMax, uvcGetDef:
			fi := d.SelectedFrameIndex()
			if req.Request == uvcGetDef {
				fi = 1
			}
			return d.buildProbeCommit(fi, int(req.Length)), statusSuccess
		case uvcGetRes:
			return make([]byte, maxProbeLen(int(req.Length))), statusSuccess
		case uvcGetLen:
			n := uint16(maxProbeLen(int(req.Length)))
			var b [2]byte
			binary.LittleEndian.PutUint16(b[:], n)
			return b[:], statusSuccess
		case uvcGetInf:
			return []byte{0x03}, statusSuccess
		}
	}
	return nil, statusStall
}

func maxProbeLen(reqLen int) int {
	if reqLen >= 34 || reqLen == 0 {
		return 34
	}
	return 26
}

func frameWidth(idx uint8) uint16 {
	if idx == 2 {
		return 640
	}
	return 1280
}

func frameHeight(idx uint8) uint16 {
	if idx == 2 {
		return 480
	}
	return 720
}

func (d *UVCDevice) buildProbeCommit(frameIdx uint8, reqLen int) []byte {
	n := maxProbeLen(reqLen)
	buf := make([]byte, n)
	w := uint32(frameWidth(frameIdx))
	h := uint32(frameHeight(frameIdx))
	binary.LittleEndian.PutUint16(buf[0:2], 0x0001)           // bmHint: dwFrameInterval
	buf[2] = 1                                                // bFormatIndex = MJPEG
	buf[3] = frameIdx                                         // bFrameIndex
	binary.LittleEndian.PutUint32(buf[4:8], uvcInterval30FPS) // 30 fps
	binary.LittleEndian.PutUint32(buf[18:22], w*h*2)          // dwMaxVideoFrameSize
	binary.LittleEndian.PutUint32(buf[22:26], bulkMaxXfr)     // dwMaxPayloadTransferSize
	if n >= 34 {
		binary.LittleEndian.PutUint32(buf[26:30], 30000000) // dwClockFrequency = 30 MHz
		buf[31] = 1                                         // bPreferedVersion
		buf[32] = 1                                         // bMinVersion
		buf[33] = 1                                         // bMaxVersion
	}
	return buf
}

// DeviceDescriptor returns the 18-byte USB 2.0 Device Descriptor.
func (d *UVCDevice) DeviceDescriptor() []byte {
	b := make([]byte, 18)
	b[0] = 18
	b[1] = descDevice
	binary.LittleEndian.PutUint16(b[2:4], 0x0200)
	b[4] = 0xEF // Misc (IAD)
	b[5] = 0x02 // Common
	b[6] = 0x01 // IAD
	b[7] = 64
	binary.LittleEndian.PutUint16(b[8:10], cameraVID)
	binary.LittleEndian.PutUint16(b[10:12], cameraPID)
	binary.LittleEndian.PutUint16(b[12:14], cameraBCD)
	b[14] = 1
	b[15] = 2
	b[16] = 3
	b[17] = 1
	return b
}

// DeviceQualifierDescriptor returns the 10-byte USB 2.0 Device Qualifier.
func (d *UVCDevice) DeviceQualifierDescriptor() []byte {
	b := make([]byte, 10)
	b[0] = 10
	b[1] = descDeviceQualifier
	binary.LittleEndian.PutUint16(b[2:4], 0x0200)
	b[4] = 0xEF
	b[5] = 0x02
	b[6] = 0x01
	b[7] = 64
	b[8] = 1
	b[9] = 0
	return b
}

// StringDescriptor encodes USB string descriptors (0=langID, 1..3 UTF-16LE).
func (d *UVCDevice) StringDescriptor(idx uint8) ([]byte, bool) {
	if idx == 0 {
		return []byte{4, descString, 0x09, 0x04}, true
	}
	var s string
	switch idx {
	case 1:
		s = "Reims-Go"
	case 2:
		s = "Reims Virtual Camera"
	case 3:
		s = "REIMS-UVC-0001"
	default:
		return nil, false
	}
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u16)*2)
	out[0] = byte(len(out))
	out[1] = descString
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(out[2+i*2:4+i*2], c)
	}
	return out, true
}

// ConfigDescriptor returns the UVC 1.00 Bulk-only Configuration Descriptor tree.
func (d *UVCDevice) ConfigDescriptor() []byte {
	vcBlock := buildVCDescriptors()
	vsBlock := buildVSDescriptors()

	var body []byte
	body = append(body, 8, 0x0B, 0, 2, 0x0E, 0x03, 0x00, 2)       // IAD
	body = append(body, 9, 0x04, 0, 0, 0, 0x0E, 0x01, 0x00, 2)    // Interface 0: VC
	body = append(body, vcBlock...)                               // CS VC
	body = append(body, 9, 0x04, 1, 0, 1, 0x0E, 0x02, 0x00, 0)    // Interface 1 Alt 0: VS (Bulk)
	body = append(body, vsBlock...)                               // CS VS
	ep := make([]byte, 7)
	ep[0] = 7
	ep[1] = 0x05
	ep[2] = bulkEPAddr
	ep[3] = 0x02 // Bulk
	binary.LittleEndian.PutUint16(ep[4:6], bulkMaxPkt)
	ep[6] = 0
	body = append(body, ep...)

	totalLen := 9 + len(body)
	cfg := make([]byte, 9, totalLen)
	cfg[0] = 9
	cfg[1] = descConfiguration
	binary.LittleEndian.PutUint16(cfg[2:4], uint16(totalLen))
	cfg[4] = 2
	cfg[5] = 1
	cfg[6] = 0
	cfg[7] = 0x80
	cfg[8] = 250
	cfg = append(cfg, body...)
	return cfg
}

func buildVCDescriptors() []byte {
	it := make([]byte, 18)
	it[0], it[1], it[2] = 18, 0x24, 0x02
	it[3] = 1
	binary.LittleEndian.PutUint16(it[4:6], 0x0201) // ITT_CAMERA
	it[14] = 3

	pu := make([]byte, 11)
	pu[0], pu[1], pu[2] = 11, 0x24, 0x05
	pu[3] = 2
	pu[4] = 1
	pu[7] = 2

	ot := make([]byte, 9)
	ot[0], ot[1], ot[2] = 9, 0x24, 0x03
	ot[3] = 3
	binary.LittleEndian.PutUint16(ot[4:6], 0x0101) // TT_STREAMING
	ot[7] = 2

	hdr := make([]byte, 13)
	vcTotal := 13 + len(it) + len(pu) + len(ot)
	hdr[0], hdr[1], hdr[2] = 13, 0x24, 0x01
	binary.LittleEndian.PutUint16(hdr[3:5], 0x0100)
	binary.LittleEndian.PutUint16(hdr[5:7], uint16(vcTotal))
	binary.LittleEndian.PutUint32(hdr[7:11], 30000000)
	hdr[11] = 1
	hdr[12] = 1

	out := make([]byte, 0, vcTotal)
	out = append(out, hdr...)
	out = append(out, it...)
	out = append(out, pu...)
	out = append(out, ot...)
	return out
}

func buildVSDescriptors() []byte {
	fmtDesc := []byte{
		11, 0x24, 0x06,
		1, 2, 1, 1,
		16, 9,
		0, 0,
	}
	f1 := buildMJPEGFrameDescriptor(1, 1280, 720)
	f2 := buildMJPEGFrameDescriptor(2, 640, 480)
	colorMatch := []byte{6, 0x24, 0x0D, 1, 1, 4}

	vsTotal := 14 + len(fmtDesc) + len(f1) + len(f2) + len(colorMatch)
	hdr := make([]byte, 14)
	hdr[0], hdr[1], hdr[2] = 14, 0x24, 0x01
	hdr[3] = 1
	binary.LittleEndian.PutUint16(hdr[4:6], uint16(vsTotal))
	hdr[6] = bulkEPAddr
	hdr[8] = 3
	hdr[12] = 1

	out := make([]byte, 0, vsTotal)
	out = append(out, hdr...)
	out = append(out, fmtDesc...)
	out = append(out, f1...)
	out = append(out, f2...)
	out = append(out, colorMatch...)
	return out
}

func buildMJPEGFrameDescriptor(idx uint8, width, height uint16) []byte {
	b := make([]byte, 30)
	b[0], b[1], b[2] = 30, 0x24, 0x07
	b[3] = idx
	binary.LittleEndian.PutUint16(b[5:7], width)
	binary.LittleEndian.PutUint16(b[7:9], height)
	bitRate := uint32(width) * uint32(height) * 16 * 30
	binary.LittleEndian.PutUint32(b[9:13], bitRate)
	binary.LittleEndian.PutUint32(b[13:17], bitRate)
	binary.LittleEndian.PutUint32(b[17:21], uint32(width)*uint32(height)*2)
	binary.LittleEndian.PutUint32(b[21:25], uvcInterval30FPS)
	b[25] = 1
	binary.LittleEndian.PutUint32(b[26:30], uvcInterval30FPS)
	return b
}
