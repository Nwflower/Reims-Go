package rootfs

import (
	"fmt"
	"os"
	"syscall"
)

// SharedDirectoryID returns an OS-specific directory identity token so a
// replaced directory at the same path invalidates prior sync state.
func SharedDirectoryID(dir *os.File) (string, error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(dir.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%08x%08x:%x", info.VolumeSerialNumber, info.FileIndexHigh,
		info.FileIndexLow, info.CreationTime.Nanoseconds()), nil
}
