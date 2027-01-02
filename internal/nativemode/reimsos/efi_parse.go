package reimsos

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
)

const (
	windowsLoader = `\EFI\Microsoft\Boot\bootmgfw.efi`
	reimsLoader   = `\EFI\ReimsOS\shimx64.efi`
)

var errLoadOption = errors.New("invalid EFI_LOAD_OPTION")

type EFILoadOption struct {
	Attributes         uint32
	FilePathListLength uint16
	Description        string
	FilePathList       []byte
	FilePath           string
	Partition          GPTPartition
}

// GPTPartition uses the unique partition GUID (not a Windows volume GUID)
// and logical block units from the Hard Drive Media Device Path.
type GPTPartition struct {
	GUID          string
	Number        uint32
	Start, Blocks uint64
}

func (p GPTPartition) valid() bool {
	return volumeUUID.MatchString(p.GUID) && p.GUID != "00000000-0000-0000-0000-000000000000" &&
		p.Number != 0 && p.Start != 0 && p.Blocks != 0 && p.Start <= ^uint64(0)-(p.Blocks-1)
}

func efiGUID(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(b),
		binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]), b[8:10], b[10:16])
}

// Accept the standard short-form HD path or an ACPI PCI root, PCI chain
// and local SATA/NVMe device. Unknown prefixes cannot prove an ESP match.
func localDiskPrefix(nodes []byte) bool {
	if len(nodes) == 0 {
		return true
	}
	if len(nodes) < 12 || string(nodes[:4]) != "\x02\x01\x0c\x00" {
		return false
	}
	hid := binary.LittleEndian.Uint32(nodes[4:])
	if hid != 0x0a0341d0 && hid != 0x0a0841d0 { // PNP0A03 / PNP0A08
		return false
	}
	nodes = nodes[12:]
	pci := false
	for len(nodes) >= 6 && string(nodes[:4]) == "\x01\x01\x06\x00" {
		if nodes[4] > 7 || nodes[5] > 31 {
			return false
		}
		pci = true
		nodes = nodes[6:]
	}
	if !pci || len(nodes) < 4 {
		return false
	}
	switch string(nodes[:4]) {
	case "\x03\x12\x0a\x00": // SATA
		return len(nodes) == 10
	case "\x03\x17\x10\x00": // NVMe
		return len(nodes) == 16 && binary.LittleEndian.Uint32(nodes[4:]) != 0
	}
	return false
}

func efiString(b []byte) (string, int, error) {
	var units []uint16
	for len(b) >= 2 {
		u := binary.LittleEndian.Uint16(b)
		if u == 0 {
			decoded := utf16.Decode(units)
			if strings.ContainsRune(string(decoded), '\uFFFD') {
				return "", 0, errLoadOption
			}
			return string(decoded), 2 * (len(units) + 1), nil
		}
		units = append(units, u)
		b = b[2:]
	}
	return "", 0, errLoadOption
}

// ParseEFILoadOption accepts one complete device path. OptionalData and
// Description are never searched for filenames or ownership evidence.
func ParseEFILoadOption(raw []byte) (EFILoadOption, error) {
	var opt EFILoadOption
	if len(raw) < 8 {
		return opt, errLoadOption
	}
	opt.Attributes = binary.LittleEndian.Uint32(raw)
	opt.FilePathListLength = binary.LittleEndian.Uint16(raw[4:])
	desc, n, err := efiString(raw[6:])
	end := 6 + n + int(opt.FilePathListLength)
	if err != nil || end > len(raw) {
		return opt, errLoadOption
	}
	opt.Description = desc
	opt.FilePathList = raw[6+n : end]
	nodes := opt.FilePathList
	var path strings.Builder
	seenHD := false
	for len(nodes) >= 4 {
		size := int(binary.LittleEndian.Uint16(nodes[2:]))
		if size < 4 || size > len(nodes) {
			return opt, errLoadOption
		}
		switch {
		case nodes[0] == 0x7f:
			if nodes[1] != 0xff || size != 4 || len(nodes) != 4 {
				return opt, errLoadOption
			}
			opt.FilePath = path.String()
			return opt, nil
		case nodes[0] == 4 && nodes[1] == 1: // MEDIA_HARDDRIVE_DP
			if size != 42 || seenHD || path.Len() != 0 {
				return opt, errLoadOption
			}
			seenHD = true
			prefix := opt.FilePathList[:len(opt.FilePathList)-len(nodes)]
			if nodes[40] == 2 && nodes[41] == 2 && localDiskPrefix(prefix) {
				opt.Partition = GPTPartition{
					Number: binary.LittleEndian.Uint32(nodes[4:]),
					Start:  binary.LittleEndian.Uint64(nodes[8:]),
					Blocks: binary.LittleEndian.Uint64(nodes[16:]),
					GUID:   efiGUID(nodes[24:40]),
				}
			}
		case nodes[0] == 4 && nodes[1] == 4: // MEDIA_FILEPATH_DP
			part, used, err := efiString(nodes[4:size])
			if err != nil || used != size-4 || part == "" {
				return opt, errLoadOption
			}
			path.WriteString(part)
		case seenHD || path.Len() != 0:
			return opt, errLoadOption
		}
		nodes = nodes[size:]
	}
	return opt, errLoadOption
}

func (o EFILoadOption) windowsDefault(esp GPTPartition) EvidenceState {
	if !o.boots(windowsLoader) || !o.Partition.valid() {
		return EvidenceFalse
	}
	if !esp.valid() {
		return EvidenceUnknown
	}
	return evidence(o.Partition == esp)
}

func (o EFILoadOption) boots(path string) bool {
	// LOAD_OPTION_ACTIVE with the boot category, never a menu application.
	return o.Attributes&0x1f01 == 1 && strings.EqualFold(o.FilePath, path)
}
