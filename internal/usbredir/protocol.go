package usbredir

import (
	"encoding/binary"
	"unicode/utf16"
)

// usbredir v0.7 packet types (usbredirproto.h).
const (
	typeHello                   uint32 = 0
	typeDeviceConnect           uint32 = 1
	typeDeviceDisconnect        uint32 = 2
	typeReset                   uint32 = 3
	typeInterfaceInfo           uint32 = 4
	typeEpInfo                  uint32 = 5
	typeSetConfiguration        uint32 = 6
	typeGetConfiguration        uint32 = 7
	typeConfigurationStatus     uint32 = 8
	typeSetAltSetting           uint32 = 9
	typeGetAltSetting           uint32 = 10
	typeAltSettingStatus        uint32 = 11
	typeStartInterruptReceiving uint32 = 15
	typeStopInterruptReceiving  uint32 = 16
	typeInterruptReceivingStat  uint32 = 17
	typeCancelDataPacket        uint32 = 21
	typeControlPacket           uint32 = 100
	typeInterruptPacket         uint32 = 103
)

const (
	statusSuccess byte = 0
	statusIOError byte = 3
	statusStall   byte = 4
)

// Capabilities advertised in usbredir hello.
const (
	capBulkStreams          uint32 = 1 << 0
	capConnectDeviceVersion uint32 = 1 << 1
	capDeviceDisconnectAck  uint32 = 1 << 3
	capEpInfoMaxPacketSize  uint32 = 1 << 4
	cap64BitIDs             uint32 = 1 << 5
	cap32BitBulkLength      uint32 = 1 << 6

	ourCaps = capBulkStreams | capConnectDeviceVersion | capDeviceDisconnectAck |
		capEpInfoMaxPacketSize | cap64BitIDs | cap32BitBulkLength

	maxPacketBodyLen = 65536
)

// fidoHIDReportDescriptor is the standard 34-byte FIDO Alliance CTAPHID report descriptor.
var fidoHIDReportDescriptor = []byte{
	0x06, 0xD0, 0xF1, // Usage Page (FIDO Alliance 0xF1D0)
	0x09, 0x01, // Usage (U2F Authenticator Device)
	0xA1, 0x01, // Collection (Application)
	0x09, 0x20, //   Usage (Input Report Data)
	0x15, 0x00, //   Logical Minimum (0)
	0x26, 0xFF, 0x00, // Logical Maximum (255)
	0x75, 0x08, //   Report Size (8)
	0x95, 0x40, //   Report Count (64)
	0x81, 0x02, //   Input (Data, Var, Abs)
	0x09, 0x21, //   Usage (Output Report Data)
	0x15, 0x00, //   Logical Minimum (0)
	0x26, 0xFF, 0x00, // Logical Maximum (255)
	0x75, 0x08, //   Report Size (8)
	0x95, 0x40, //   Report Count (64)
	0x91, 0x02, //   Output (Data, Var, Abs)
	0xC0, // End Collection
}

// virtualProductID presents composite YubiKeys (e.g. 1050:0406) as FIDO-only
// (1050:0402) so the guest OS binds a single HID interface without waiting for
// unforwarded CCID/OTP interfaces.
func virtualProductID(vid, pid uint16) uint16 {
	if vid == 0x1050 {
		return 0x0402
	}
	return pid
}

func buildDeviceDescriptor(vid, pid uint16) []byte {
	d := make([]byte, 18)
	d[0] = 18
	d[1] = 0x01 // Device
	binary.LittleEndian.PutUint16(d[2:4], 0x0200)
	d[7] = 64 // bMaxPacketSize0
	binary.LittleEndian.PutUint16(d[8:10], vid)
	binary.LittleEndian.PutUint16(d[10:12], virtualProductID(vid, pid))
	binary.LittleEndian.PutUint16(d[12:14], 0x0543) // bcdDevice
	d[14] = 1                                       // iManufacturer
	d[15] = 2                                       // iProduct
	d[16] = 3                                       // iSerialNumber
	d[17] = 1                                       // bNumConfigurations
	return d
}

func buildHIDDescriptor() []byte {
	return []byte{
		9,
		0x21, // HID
		0x11, 0x01,
		0x00,
		0x01,
		0x22, // Report
		byte(len(fidoHIDReportDescriptor)), 0x00,
	}
}

func buildConfigurationDescriptor() []byte {
	c := make([]byte, 41)
	// Configuration descriptor (9 bytes)
	c[0] = 9
	c[1] = 0x02
	binary.LittleEndian.PutUint16(c[2:4], 41)
	c[4] = 1 // bNumInterfaces
	c[5] = 1 // bConfigurationValue
	c[7] = 0x80
	c[8] = 50 // 100 mA

	// Interface descriptor (9 bytes)
	c[9] = 9
	c[10] = 0x04
	c[13] = 2    // IN 0x81 + OUT 0x01
	c[14] = 0x03 // HID

	// HID descriptor (9 bytes)
	copy(c[18:27], buildHIDDescriptor())

	// Interrupt IN 0x81 (7 bytes)
	c[27] = 7
	c[28] = 0x05
	c[29] = 0x81
	c[30] = 0x03
	binary.LittleEndian.PutUint16(c[31:33], 64)
	c[33] = 5

	// Interrupt OUT 0x01 (7 bytes)
	c[34] = 7
	c[35] = 0x05
	c[36] = 0x01
	c[37] = 0x03
	binary.LittleEndian.PutUint16(c[38:40], 64)
	c[40] = 5
	return c
}

func buildStringDescriptor(index byte, mfg, prod, serial string) []byte {
	if index == 0 {
		return []byte{4, 0x03, 0x09, 0x04} // en-US
	}
	var text string
	switch index {
	case 1:
		text = mfg
	case 2:
		text = prod
	case 3:
		text = serial
	default:
		return nil
	}
	u16 := utf16.Encode([]rune(text))
	maxUnits := (254 - 2) / 2
	if len(u16) > maxUnits {
		u16 = u16[:maxUnits]
	}
	buf := make([]byte, 2+len(u16)*2)
	buf[0] = byte(len(buf))
	buf[1] = 0x03
	for i, ch := range u16 {
		binary.LittleEndian.PutUint16(buf[2+i*2:4+i*2], ch)
	}
	return buf
}

func buildHelloPayload() []byte {
	p := make([]byte, 68)
	copy(p, "ReimsFidoBridge 1.0")
	binary.LittleEndian.PutUint32(p[64:68], ourCaps)
	return p
}

func buildInterfaceInfoPayload() []byte {
	p := make([]byte, 132)
	binary.LittleEndian.PutUint32(p[0:4], 1) // interface_count = 1
	p[4] = 0                                 // interface[0] = 0
	p[36] = 0x03                             // interface_class[0] = HID
	return p
}

func buildEpInfoPayload(useBulkStreams bool) []byte {
	size := 160
	if useBulkStreams {
		size = 288
	}
	p := make([]byte, size)
	for i := range 32 {
		p[i] = 255 // invalid endpoint
	}
	p[0] = 0  // EP 0x00 OUT control
	p[16] = 0 // EP 0x80 IN control
	p[1] = 3  // EP 0x01 OUT interrupt
	p[17] = 3 // EP 0x81 IN interrupt

	p[32+1] = 5  // interval OUT 1
	p[32+17] = 5 // interval IN 1

	p[64+1] = 0  // interface OUT 1
	p[64+17] = 0 // interface IN 1

	binary.LittleEndian.PutUint16(p[96+0*2:98+0*2], 64)
	binary.LittleEndian.PutUint16(p[96+16*2:98+16*2], 64)
	binary.LittleEndian.PutUint16(p[96+1*2:98+1*2], 64)
	binary.LittleEndian.PutUint16(p[96+17*2:98+17*2], 64)
	return p
}

func buildDeviceConnectPayload(vid, pid uint16) []byte {
	p := make([]byte, 10)
	p[0] = 1 // usb_redir_speed_full (12 Mb/s)
	binary.LittleEndian.PutUint16(p[4:6], vid)
	binary.LittleEndian.PutUint16(p[6:8], virtualProductID(vid, pid))
	binary.LittleEndian.PutUint16(p[8:10], 0x0543)
	return p
}

func encodeFrame(pktType uint32, id uint64, payload []byte, use64BitIDs bool) []byte {
	hdrLen := 12
	if use64BitIDs {
		hdrLen = 16
	}
	frame := make([]byte, hdrLen+len(payload))
	binary.LittleEndian.PutUint32(frame[0:4], pktType)
	binary.LittleEndian.PutUint32(frame[4:8], uint32(len(payload)))
	if use64BitIDs {
		binary.LittleEndian.PutUint64(frame[8:16], id)
	} else {
		binary.LittleEndian.PutUint32(frame[8:12], uint32(id))
	}
	copy(frame[hdrLen:], payload)
	return frame
}
