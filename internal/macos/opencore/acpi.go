package opencore

import "encoding/binary"

// DefaultSSDTECUSBXName is the filename of the built-in EC + USBX ACPI table
// placed under EFI/OC/ACPI/.
const DefaultSSDTECUSBXName = "SSDT-EC-USBX.aml"

const (
	amlScopeOp   = 0x10
	amlNameOp    = 0x08
	amlMethodOp  = 0x14
	amlIfOp      = 0xa0
	amlElseOp    = 0xa1
	amlReturnOp  = 0xa4
	amlLEqualOp  = 0x93
	amlBufferOp  = 0x11
	amlPackageOp = 0x12
	amlArg2Op    = 0x6a
)

// BuildSSDTECUSBX encodes the Darwin-only EC (ACID0001 under \_SB.PCI0) and
// USBX (under \_SB) ACPI SSDT table in AML with header and checksum included.
func BuildSSDTECUSBX() []byte {
	usbx := amlDevice("USBX", amlConcat(
		amlName("_ADR", amlInteger(0)),
		amlMethod("_DSM", 4, amlConcat(
			amlIf(
				amlConcat([]byte{amlLEqualOp, amlArg2Op}, amlInteger(0)),
				amlReturn(amlPkg([]byte{amlBufferOp}, amlConcat(amlInteger(1), []byte{0x03}))),
			),
			amlReturn(amlPkg([]byte{amlPackageOp}, amlConcat(
				[]byte{0x08},
				amlString("kUSBSleepPowerSupply"), amlInteger(0x13ec),
				amlString("kUSBSleepPortCurrentLimit"), amlInteger(0x0834),
				amlString("kUSBWakePowerSupply"), amlInteger(0x13ec),
				amlString("kUSBWakePortCurrentLimit"), amlInteger(0x0834),
			))),
		)),
		amlSTADarwinOnly(),
	))
	ec := amlDevice("EC", amlConcat(
		amlName("_HID", amlString("ACID0001")),
		amlSTADarwinOnly(),
	))
	body := amlConcat(
		amlPkg([]byte{amlScopeOp}, amlConcat(amlNamePath(`\_SB`), usbx)),
		amlPkg([]byte{amlScopeOp}, amlConcat(amlNamePath(`\_SB.PCI0`), ec)),
	)
	return amlTable([4]byte{'S', 'S', 'D', 'T'}, 2, [6]byte{'R', 'E', 'I', 'M', 'S', ' '}, [8]byte{'E', 'c', 'U', 's', 'b', 'x', ' ', ' '}, 0x1000, body)
}

func amlSTADarwinOnly() []byte {
	osi := amlNameSeg("_OSI")
	return amlMethod("_STA", 0, amlConcat(
		amlIf(amlConcat(osi[:], amlString("Darwin")), amlReturn(amlInteger(0x0f))),
		amlPkg([]byte{amlElseOp}, amlReturn(amlInteger(0))),
	))
}

func amlTable(sig [4]byte, rev byte, oemID [6]byte, oemTableID [8]byte, oemRev uint32, body []byte) []byte {
	out := make([]byte, 36+len(body))
	copy(out[0:4], sig[:])
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)))
	out[8] = rev
	copy(out[10:16], oemID[:])
	copy(out[16:24], oemTableID[:])
	binary.LittleEndian.PutUint32(out[24:28], oemRev)
	copy(out[28:32], "RGO ")
	binary.LittleEndian.PutUint32(out[32:36], 1)
	copy(out[36:], body)
	var sum byte
	for _, b := range out {
		sum += b
	}
	out[9] = -sum
	return out
}

func amlPkg(op, body []byte) []byte {
	n := len(body)
	var lenBytes int
	switch {
	case n+1 < 0x40:
		lenBytes = 1
	case n+2 < 0x1000:
		lenBytes = 2
	case n+3 < 0x100000:
		lenBytes = 3
	default:
		lenBytes = 4
	}
	total := n + lenBytes
	out := make([]byte, 0, len(op)+lenBytes+n)
	out = append(out, op...)
	if lenBytes == 1 {
		out = append(out, byte(total))
	} else {
		out = append(out, byte((lenBytes-1)<<6)|byte(total&0x0f))
		for i := 0; i < lenBytes-1; i++ {
			out = append(out, byte(total>>(4+8*i)))
		}
	}
	return append(out, body...)
}

func amlNameSeg(s string) [4]byte {
	seg := [4]byte{'_', '_', '_', '_'}
	for i := 0; i < len(s) && i < 4; i++ {
		seg[i] = s[i]
	}
	return seg
}

func amlNamePath(path string) []byte {
	trimmed := path
	for len(trimmed) > 0 && trimmed[0] == '\\' {
		trimmed = trimmed[1:]
	}
	var segs [][4]byte
	start := 0
	for i := 0; i <= len(trimmed); i++ {
		if i == len(trimmed) || trimmed[i] == '.' {
			segs = append(segs, amlNameSeg(trimmed[start:i]))
			start = i + 1
		}
	}
	out := []byte{'\\'}
	switch len(segs) {
	case 1:
	case 2:
		out = append(out, 0x2e)
	default:
		out = append(out, 0x2f, byte(len(segs)))
	}
	for _, s := range segs {
		out = append(out, s[:]...)
	}
	return out
}

func amlInteger(x uint64) []byte {
	switch {
	case x == 0:
		return []byte{0x00}
	case x == 1:
		return []byte{0x01}
	case x <= 0xff:
		return []byte{0x0a, byte(x)}
	case x <= 0xffff:
		var b [3]byte
		b[0] = 0x0b
		binary.LittleEndian.PutUint16(b[1:], uint16(x))
		return b[:]
	case x <= 0xffffffff:
		var b [5]byte
		b[0] = 0x0c
		binary.LittleEndian.PutUint32(b[1:], uint32(x))
		return b[:]
	default:
		var b [9]byte
		b[0] = 0x0e
		binary.LittleEndian.PutUint64(b[1:], x)
		return b[:]
	}
}

func amlString(s string) []byte {
	out := make([]byte, 0, len(s)+2)
	out = append(out, 0x0d)
	out = append(out, s...)
	return append(out, 0x00)
}

func amlName(n string, val []byte) []byte {
	seg := amlNameSeg(n)
	return amlConcat([]byte{amlNameOp}, seg[:], val)
}

func amlDevice(n string, body []byte) []byte {
	seg := amlNameSeg(n)
	return amlPkg([]byte{0x5b, 0x82}, amlConcat(seg[:], body))
}

func amlMethod(n string, args byte, body []byte) []byte {
	seg := amlNameSeg(n)
	return amlPkg([]byte{amlMethodOp}, amlConcat(seg[:], []byte{args & 7}, body))
}

func amlIf(pred, body []byte) []byte {
	return amlPkg([]byte{amlIfOp}, amlConcat(pred, body))
}

func amlReturn(val []byte) []byte {
	return amlConcat([]byte{amlReturnOp}, val)
}

func amlConcat(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
