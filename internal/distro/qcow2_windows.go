//go:build windows

package distro

import (
	"os"
	"syscall"
)

// fsctlSetSparse is the Windows FSCTL_SET_SPARSE control code
// (CTL_CODE(FILE_DEVICE_FILE_SYSTEM, 49, METHOD_BUFFERED, FILE_SPECIAL_ACCESS)).
const fsctlSetSparse uint32 = 0x000900C4

// setSparseFile marks f as an NTFS sparse file before Truncate so sparse
// multi-GB RAW outputs allocate zero physical blocks for unallocated clusters.
// Filesystems that do not support sparse files (e.g. FAT32/exFAT) fall back
// cleanly without failing conversion.
func setSparseFile(f *os.File) error {
	var bytesReturned uint32
	err := syscall.DeviceIoControl(
		syscall.Handle(f.Fd()),
		fsctlSetSparse,
		nil, 0,
		nil, 0,
		&bytesReturned,
		nil,
	)
	if err != nil {
		// Treat unsupported filesystem errors as best-effort fallback.
		return nil
	}
	return nil
}
