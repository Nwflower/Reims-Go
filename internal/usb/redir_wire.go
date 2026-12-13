// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
)

// The usbredir protocol, version 0.7, as QEMU's usb-redir device speaks it
// through libusbredirparser. Every integer is little-endian and every structure
// is packed. Ported from weims-vgpu's Weims.Usb/Redir/Wire.cs.
const (
	wireVersionLength = 64
	wireEndpoints     = 32
	wireMaxInterfaces = 32

	// maxBulkTransfer is libusbredirparser's limit for one bulk transfer, and
	// maxPacket the largest packet either end accepts.
	maxBulkTransfer = 128 << 20
	maxPacket       = 1024 + maxBulkTransfer
)

// The endpoint types the protocol uses, 255 where an endpoint does not exist.
const (
	wireTypeControl   byte = 0
	wireTypeIso       byte = 1
	wireTypeBulk      byte = 2
	wireTypeInterrupt byte = 3
	wireTypeInvalid   byte = 255
)

// redirType is a packet type.
type redirType uint32

const (
	typeHello                    redirType = 0
	typeDeviceConnect            redirType = 1
	typeDeviceDisconnect         redirType = 2
	typeReset                    redirType = 3
	typeInterfaceInfo            redirType = 4
	typeEpInfo                   redirType = 5
	typeSetConfiguration         redirType = 6
	typeGetConfiguration         redirType = 7
	typeConfigurationStatus      redirType = 8
	typeSetAltSetting            redirType = 9
	typeGetAltSetting            redirType = 10
	typeAltSettingStatus         redirType = 11
	typeStartIsoStream           redirType = 12
	typeStopIsoStream            redirType = 13
	typeIsoStreamStatus          redirType = 14
	typeStartInterruptReceiving  redirType = 15
	typeStopInterruptReceiving   redirType = 16
	typeInterruptReceivingStatus redirType = 17
	typeAllocBulkStreams         redirType = 18
	typeFreeBulkStreams          redirType = 19
	typeBulkStreamsStatus        redirType = 20
	typeCancelDataPacket         redirType = 21
	typeFilterReject             redirType = 22
	typeFilterFilter             redirType = 23
	typeDeviceDisconnectAck      redirType = 24
	typeStartBulkReceiving       redirType = 25
	typeStopBulkReceiving        redirType = 26
	typeBulkReceivingStatus      redirType = 27
	typeControlPacket            redirType = 100
	typeBulkPacket               redirType = 101
	typeIsoPacket                redirType = 102
	typeInterruptPacket          redirType = 103
	typeBufferedBulkPacket       redirType = 104
)

// redirCaps are the hello packet's capability bits.
type redirCaps uint32

const (
	capBulkStreams          redirCaps = 1 << 0
	capConnectDeviceVersion redirCaps = 1 << 1
	capFilter               redirCaps = 1 << 2
	capDeviceDisconnectAck  redirCaps = 1 << 3
	capEpInfoMaxPacketSize  redirCaps = 1 << 4
	capIDs64                redirCaps = 1 << 5
	capBulkLength32         redirCaps = 1 << 6
	capBulkReceiving        redirCaps = 1 << 7
)

// usbStatus is a transfer's outcome; the values are the protocol's.
type usbStatus byte

const (
	statusSuccess   usbStatus = 0
	statusCancelled usbStatus = 1
	statusInvalid   usbStatus = 2
	statusIOError   usbStatus = 3
	statusStall     usbStatus = 4
	statusTimeout   usbStatus = 5
	statusBabble    usbStatus = 6
)

// usbSpeed is a device's speed; the values are the protocol's.
type usbSpeed byte

const (
	speedLow     usbSpeed = 0
	speedFull    usbSpeed = 1
	speedHigh    usbSpeed = 2
	speedSuper   usbSpeed = 3
	speedUnknown usbSpeed = 255
)

// redirPacket is one packet: the protocol header's type and id, the type's own
// header, and the data after it.
type redirPacket struct {
	Type   redirType
	ID     uint64
	Header []byte
	Data   []byte
}

// endpointIndex is the index of an endpoint address in the protocol's tables of
// 32: OUT 0-15, then IN 0-15.
func endpointIndex(endpoint byte) int { return int((endpoint&0x80)>>3) | int(endpoint&0x0f) }

// endpointAddress is the reverse of endpointIndex.
func endpointAddress(index int) byte { return byte(((index & 0x10) << 3) | (index & 0x0f)) }

// headerLength is the protocol header's length: a capability changes a packet's
// layout only when both ends have it.
func headerLength(ours, peer redirCaps) int {
	if ours&peer&capIDs64 != 0 {
		return 16
	}
	return 12
}

// errUnknownPacket is a packet type this version of the protocol does not know.
var errUnknownPacket = errors.New("usb: unknown usbredir packet type")

// typeHeaderLength is the length of a type's own header, or -1 for a type this
// version does not know.
func typeHeaderLength(t redirType, ours, peer redirCaps) int {
	both := ours & peer
	switch t {
	case typeHello:
		return wireVersionLength
	case typeDeviceConnect:
		if both&capConnectDeviceVersion != 0 {
			return 10
		}
		return 8
	case typeDeviceDisconnect, typeReset, typeGetConfiguration, typeCancelDataPacket,
		typeFilterReject, typeFilterFilter, typeDeviceDisconnectAck:
		return 0
	case typeInterfaceInfo:
		return 4 + 4*wireMaxInterfaces
	case typeEpInfo:
		switch {
		case both&capBulkStreams != 0:
			return 288
		case both&capEpInfoMaxPacketSize != 0:
			return 160
		}
		return 96
	case typeSetConfiguration, typeGetAltSetting, typeStopIsoStream,
		typeStartInterruptReceiving, typeStopInterruptReceiving:
		return 1
	case typeConfigurationStatus, typeSetAltSetting, typeIsoStreamStatus, typeInterruptReceivingStatus:
		return 2
	case typeAltSettingStatus, typeStartIsoStream:
		return 3
	case typeAllocBulkStreams:
		return 8
	case typeFreeBulkStreams:
		return 4
	case typeBulkStreamsStatus:
		return 9
	case typeStartBulkReceiving, typeBufferedBulkPacket, typeControlPacket:
		return 10
	case typeStopBulkReceiving:
		return 5
	case typeBulkReceivingStatus:
		return 6
	case typeBulkPacket:
		if both&capBulkLength32 != 0 {
			return 10
		}
		return 8
	case typeIsoPacket, typeInterruptPacket:
		return 4
	}
	return -1
}

// frame renders one packet as the bytes that go on the wire.
func frame(t redirType, id uint64, header, data []byte, hdrLen int) []byte {
	out := make([]byte, hdrLen+len(header)+len(data))
	binary.LittleEndian.PutUint32(out, uint32(t))
	binary.LittleEndian.PutUint32(out[4:], uint32(len(header)+len(data)))
	if hdrLen == 16 {
		binary.LittleEndian.PutUint64(out[8:], id)
	} else {
		binary.LittleEndian.PutUint32(out[8:], uint32(id))
	}
	copy(out[hdrLen:], header)
	copy(out[hdrLen+len(header):], data)
	return out
}

// helloPacket is the hello's header and data: a version text of 64 bytes, then
// the capability words.
func helloPacket(version string, caps redirCaps) (header, data []byte) {
	header = make([]byte, wireVersionLength)
	if len(version) > wireVersionLength-1 {
		version = version[:wireVersionLength-1]
	}
	copy(header, version)
	data = make([]byte, 4)
	binary.LittleEndian.PutUint32(data, uint32(caps))
	return header, data
}

func u16(b []byte, at int) uint16 { return binary.LittleEndian.Uint16(b[at:]) }
func u32(b []byte, at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }

func putU16(b []byte, at int, v int)    { binary.LittleEndian.PutUint16(b[at:], uint16(v)) }
func putU32(b []byte, at int, v uint32) { binary.LittleEndian.PutUint32(b[at:], v) }
