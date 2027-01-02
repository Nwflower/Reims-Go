//go:build windows

package paging

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemPageFileInformationEx is SYSTEM_INFORMATION_CLASS 144 (Windows 8+):
// SYSTEM_PAGEFILE_INFORMATION followed by the file's minimum and maximum size,
// which the plain class 18 leaves out.
const systemPageFileInformationEx = 144

// Offsets inside one SYSTEM_PAGEFILE_INFORMATION_EX entry on 64-bit Windows.
const (
	pfNextEntryOffset = 0  // ULONG
	pfTotalSize       = 4  // ULONG, pages
	pfNameLength      = 16 // UNICODE_STRING.Length, bytes
	pfNameBuffer      = 24 // UNICODE_STRING.Buffer
	pfMaximumSize     = 36 // ULONG, pages
	pfEntryMinSize    = 40
)

// rawPagingFile is one entry as NtQuerySystemInformation returns it.
type rawPagingFile struct {
	Name      string // NT path such as `\??\C:\pagefile.sys`
	SizePg    uint32
	MaxSizePg uint32
}

// parsePagingFilesEx walks the SYSTEM_PAGEFILE_INFORMATION_EX list in buf.
// base is the address of buf[0]: the kernel writes each name into buf and
// stores its address, so a name is read back by offset and only when it lies
// inside buf.
func parsePagingFilesEx(buf []byte, base uintptr) ([]rawPagingFile, error) {
	var out []rawPagingFile
	off := 0
	for {
		if off < 0 || off+pfEntryMinSize > len(buf) {
			return nil, errors.New("paging file list is truncated")
		}
		e := buf[off:]
		next := binary.LittleEndian.Uint32(e[pfNextEntryOffset:])
		nameLen := int(binary.LittleEndian.Uint16(e[pfNameLength:]))
		namePtr := uintptr(binary.LittleEndian.Uint64(e[pfNameBuffer:]))
		name := ""
		if nameLen > 0 && namePtr >= base {
			start := int(namePtr - base)
			if start >= 0 && start+nameLen <= len(buf) {
				u := make([]uint16, nameLen/2)
				for i := range u {
					u[i] = binary.LittleEndian.Uint16(buf[start+2*i:])
				}
				name = string(utf16.Decode(u))
			}
		}
		out = append(out, rawPagingFile{
			Name:      name,
			SizePg:    binary.LittleEndian.Uint32(e[pfTotalSize:]),
			MaxSizePg: binary.LittleEndian.Uint32(e[pfMaximumSize:]),
		})
		if next == 0 {
			return out, nil
		}
		off += int(next)
	}
}

// pagingFileVolume turns `\??\C:\pagefile.sys` into `C:\`.
func pagingFileVolume(ntPath string) string {
	p := strings.TrimPrefix(ntPath, `\??\`)
	if vol := filepath.VolumeName(p); vol != "" {
		return vol + `\`
	}
	return ""
}

// ProbePagingFiles lists active Windows paging files with their maximum sizes
// and free volume space so native-mode budget sampling can reuse the exact same
// expansion headroom calculation without double-counting Report.CommitAvailGB.
func ProbePagingFiles() ([]PagingFile, error) {
	size := 16 * 1024
	for {
		buf := make([]byte, size)
		var ret uint32
		err := windows.NtQuerySystemInformation(systemPageFileInformationEx, unsafe.Pointer(&buf[0]), uint32(len(buf)), &ret)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && size < 1<<20 {
			size *= 4
			continue
		}
		if err != nil {
			return nil, err
		}
		if ret == 0 {
			return nil, nil
		}
		raw, err := parsePagingFilesEx(buf[:ret], uintptr(unsafe.Pointer(&buf[0])))
		if err != nil {
			return nil, err
		}
		pageGB := float64(os.Getpagesize()) / (1024 * 1024 * 1024)
		files := make([]PagingFile, 0, len(raw))
		for _, r := range raw {
			vol := pagingFileVolume(r.Name)
			if vol == "" {
				continue
			}
			free, ok := FreeDiskGB(vol)
			if !ok {
				continue
			}
			files = append(files, PagingFile{
				Volume:       vol,
				CurrentGB:    float64(r.SizePg) * pageGB,
				MaxGB:        float64(r.MaxSizePg) * pageGB,
				VolumeFreeGB: free,
			})
		}
		return files, nil
	}
}

var procGetDiskFreeSpaceExW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func FreeDiskGB(path string) (float64, bool) {
	vol := filepath.VolumeName(path)
	if vol != "" {
		path = vol + `\`
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var freeBytesAvail, totalBytes, totalFree uint64
	r, _, _ := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeBytesAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 {
		return 0, false
	}
	return float64(freeBytesAvail) / (1024 * 1024 * 1024), true
}
