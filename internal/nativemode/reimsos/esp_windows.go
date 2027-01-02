//go:build windows

package reimsos

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	ioctlStorageGetDeviceNumber = 0x002d1080
	fixedMedia                  = 12
	removableMedia              = 11
	ioctlDiskGetPartitionInfoEx = 0x00070048
	ioctlDiskGetDriveGeometryEx = 0x000700a0
	espTypeGUID                 = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
)

func systemESP() (GPTPartition, error) {
	esp, err := querySystemPartition()
	if err != nil {
		return GPTPartition{}, fmt.Errorf("%w: %w", ErrEvidenceUnknown, err)
	}
	return esp, nil
}

// Use Windows' system partition even when the OS volume is on a different
// disk or several disks contain an ESP. Never guess from enumeration order.
func querySystemPartition() (GPTPartition, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\Setup`, registry.QUERY_VALUE)
	if err != nil {
		return GPTPartition{}, err
	}
	defer key.Close()
	device, kind, err := key.GetStringValue("SystemPartition")
	if err != nil {
		return GPTPartition{}, err
	}
	const prefix = `\Device\HarddiskVolume`
	suffix, ok := strings.CutPrefix(device, prefix)
	number, err := strconv.ParseUint(suffix, 10, 32)
	if kind != registry.SZ || !ok || err != nil || number == 0 || strconv.FormatUint(number, 10) != suffix {
		return GPTPartition{}, fmt.Errorf("invalid system partition device")
	}

	anchor, err := inspectVolume(`\\?\GLOBALROOT` + device)
	if err != nil {
		return GPTPartition{}, err
	}
	if !anchor.fixed || !anchor.part.valid() {
		return GPTPartition{}, fmt.Errorf("SystemPartition is not a fixed GPT ESP")
	}
	candidates, err := enumerateESPs()
	if err != nil {
		return GPTPartition{}, err
	}
	return matchESP(anchor, candidates)
}

type espVolume struct {
	disk   uint32
	part   GPTPartition
	sector uint32
	fixed  bool
}

func matchESP(anchor espVolume, candidates []espVolume) (GPTPartition, error) {
	type location struct{ disk, number uint32 }
	locations := make(map[location]bool)
	guids := make(map[string]bool)
	matched := false
	for _, v := range candidates {
		if !v.fixed {
			continue
		}
		key := location{v.disk, v.part.Number}
		if locations[key] || guids[v.part.GUID] {
			return GPTPartition{}, fmt.Errorf("ambiguous fixed ESP identity on disk %d partition %d", v.disk, v.part.Number)
		}
		locations[key], guids[v.part.GUID] = true, true
		if v == anchor {
			matched = true
		}
	}
	if !matched || !anchor.part.valid() {
		return GPTPartition{}, fmt.Errorf("SystemPartition does not match any of %d fixed GPT ESPs", len(locations))
	}
	if len(locations) > 1 {
		return GPTPartition{}, fmt.Errorf("ambiguous multiple fixed GPT ESPs: %d", len(locations))
	}
	return anchor.part, nil
}

func enumerateESPs() ([]espVolume, error) {
	var buf [windows.MAX_PATH]uint16
	search, err := windows.FindFirstVolume(&buf[0], uint32(len(buf)))
	if err != nil {
		return nil, err
	}
	defer windows.FindVolumeClose(search)
	var volumes []espVolume
	for {
		path := strings.TrimSuffix(windows.UTF16ToString(buf[:]), `\`)
		v, err := inspectVolume(path)
		if err != nil {
			return nil, fmt.Errorf("inspect volume %s: %w", path, err)
		}
		if v.part.valid() {
			volumes = append(volumes, v)
		}
		err = windows.FindNextVolume(search, &buf[0], uint32(len(buf)))
		if err == windows.ERROR_NO_MORE_FILES {
			return volumes, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func inspectVolume(path string) (espVolume, error) {
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(path), 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return espVolume{}, err
	}
	defer windows.CloseHandle(h)
	read := func(code uint32, buf []byte, minSize uint32) error {
		var n uint32
		if err := windows.DeviceIoControl(h, code, nil, 0, &buf[0], uint32(len(buf)), &n, nil); err != nil {
			return fmt.Errorf("IOCTL %#x: %w", code, err)
		}
		if n < minSize || n > uint32(len(buf)) {
			return fmt.Errorf("invalid disk metadata size %d", n)
		}
		return nil
	}
	var device [12]byte // STORAGE_DEVICE_NUMBER
	if err := read(ioctlStorageGetDeviceNumber, device[:], 12); err != nil {
		return espVolume{}, err
	}
	le := binary.LittleEndian
	if le.Uint32(device[:]) != 7 {
		return espVolume{}, nil
	} // FILE_DEVICE_DISK
	var part [144]byte
	if err := read(ioctlDiskGetPartitionInfoEx, part[:], 144); err != nil {
		return espVolume{}, err
	}
	if le.Uint32(part[:]) != 1 || efiGUID(part[32:48]) != espTypeGUID {
		return espVolume{}, nil
	}
	var geometry [256]byte
	if err := read(ioctlDiskGetDriveGeometryEx, geometry[:], 32); err != nil {
		return espVolume{}, err
	}
	return decodeVolume(device, part, geometry)
}

func decodeVolume(device [12]byte, part [144]byte, geometry [256]byte) (espVolume, error) {
	le := binary.LittleEndian
	disk := le.Uint32(device[4:])
	if disk == ^uint32(0) || le.Uint32(device[8:]) != le.Uint32(part[24:]) {
		return espVolume{}, fmt.Errorf("inconsistent ESP device number")
	}
	media := le.Uint32(geometry[8:])
	if media == removableMedia {
		return espVolume{}, nil
	}
	if media != fixedMedia {
		return espVolume{}, fmt.Errorf("unknown ESP media type %d", media)
	}
	p, err := decodeESP(part[:], geometry[:])
	if err != nil {
		return espVolume{}, err
	}
	return espVolume{disk, p, le.Uint32(geometry[20:]), true}, nil
}

func decodeESP(part, geometry []byte) (GPTPartition, error) {
	// The partition union starts at byte 32. GPT.PartitionType and
	// GPT.PartitionId are distinct GUIDs in EFI byte order.
	const partitionStyleGPT = 1
	le := binary.LittleEndian
	if len(part) < 144 || len(geometry) < 32 || le.Uint32(part) != partitionStyleGPT || efiGUID(part[32:48]) != espTypeGUID {
		return GPTPartition{}, fmt.Errorf("missing GPT ESP metadata")
	}
	offset, length := le.Uint64(part[8:]), le.Uint64(part[16:])
	sector := uint64(le.Uint32(geometry[20:])) // DISK_GEOMETRY.BytesPerSector
	if sector < 512 || sector&(sector-1) != 0 || int64(offset) <= 0 || int64(length) <= 0 ||
		offset%sector != 0 || length%sector != 0 {
		return GPTPartition{}, fmt.Errorf("invalid ESP geometry")
	}
	esp := GPTPartition{GUID: efiGUID(part[48:64]), Number: le.Uint32(part[24:]), Start: offset / sector, Blocks: length / sector}
	if !esp.valid() {
		return GPTPartition{}, fmt.Errorf("invalid ESP identity")
	}
	return esp, nil
}
