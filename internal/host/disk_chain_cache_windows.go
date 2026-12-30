//go:build windows

package host

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func chainFileVersion(path string) (chainVersion, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return chainVersion{}, false
	}
	// Read metadata and identity from the same handle. No image data access,
	// and no lazy path lookup that could see the replacement on both sides.
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return chainVersion{}, true
		}
		// An image may still be inspectable even if the ID is unavailable.
		// Do not retain the result of such a scan.
		_, statErr := os.Stat(path)
		return chainVersion{exists: statErr == nil}, false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return chainVersion{exists: true}, false
	}
	return chainVersion{
		exists:   true,
		size:     int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow),
		modified: time.Unix(0, info.LastWriteTime.Nanoseconds()),
		mode:     info.FileAttributes,
		id: chainFileID{
			volume: uint64(info.VolumeSerialNumber),
			index:  uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
		},
	}, true
}
