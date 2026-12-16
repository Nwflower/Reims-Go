package reims

import (
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

func recoverSnapshotNames(diskPath string, snapshots []DiskSnapshot) error {
	return recoverSnapshotNamesForCodePage(diskPath, snapshots, windows.GetACP())
}

// qemu-img's JSON serializer replaces invalid UTF-8, but the qcow2 snapshot table
// still contains the original bytes. Leave valid UTF-8 and names from unknown
// code pages alone. See https://www.qemu.org/docs/master/interop/qcow2.html#snapshots.
func recoverSnapshotNamesForCodePage(diskPath string, snapshots []DiskSnapshot, codePage uint32) error {
	var damaged map[string]int
	for i, snap := range snapshots {
		if strings.ContainsRune(snap.Name, utf8.RuneError) {
			if damaged == nil {
				damaged = make(map[string]int)
			}
			damaged[snap.ID] = i
		}
	}
	if len(damaged) == 0 {
		return nil
	}

	file, err := os.Open(diskPath)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := uint64(info.Size())
	var header [72]byte
	if _, err := file.ReadAt(header[:], 0); err != nil {
		return err
	}
	count := binary.BigEndian.Uint32(header[60:64])
	offset := binary.BigEndian.Uint64(header[64:72])
	if string(header[:4]) != "QFI\xfb" || uint64(count) != uint64(len(snapshots)) || offset < uint64(len(header)) {
		return errors.New("QCOW2 snapshot table does not match qemu-img output")
	}

	var entry [40]byte
	for i := uint32(0); i < count && len(damaged) > 0; i++ {
		if offset > size || uint64(len(entry)) > size-offset {
			return errors.New("QCOW2 snapshot table is truncated")
		}
		if _, err := file.ReadAt(entry[:], int64(offset)); err != nil {
			return err
		}
		idSize := uint64(binary.BigEndian.Uint16(entry[12:14]))
		nameSize := uint64(binary.BigEndian.Uint16(entry[14:16]))
		stringsOffset := offset + uint64(len(entry)) + uint64(binary.BigEndian.Uint32(entry[36:40]))
		end := stringsOffset + idSize + nameSize
		if end > size {
			return errors.New("QCOW2 snapshot tag exceeds image size")
		}
		tag := make([]byte, idSize+nameSize)
		if _, err := file.ReadAt(tag, int64(stringsOffset)); err != nil {
			return err
		}
		id := string(tag[:idSize])
		if index, ok := damaged[id]; ok {
			if snapshots[index].CreatedAt != int64(binary.BigEndian.Uint32(entry[16:20])) {
				return errors.New("QCOW2 snapshot tags changed while reading the image")
			}
			rawName := tag[idSize:]
			if !utf8.Valid(rawName) {
				const mbErrInvalidChars = 8
				words := make([]uint16, len(rawName))
				n, err := windows.MultiByteToWideChar(codePage, mbErrInvalidChars, &rawName[0], int32(len(rawName)), &words[0], int32(len(words)))
				if err == nil {
					snapshots[index].Name = windows.UTF16ToString(words[:n])
				}
			}
			delete(damaged, id)
		}
		offset = (end + 7) &^ 7
	}
	if len(damaged) != 0 {
		return errors.New("QCOW2 snapshot tags changed while reading the image")
	}
	return nil
}
