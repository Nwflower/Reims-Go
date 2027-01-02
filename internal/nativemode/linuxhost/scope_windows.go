package linuxhost

import (
	"os"

	"golang.org/x/sys/windows"
)

// Use the volume and file index for directory-backed fixtures on Windows.
func scopeIdentity(dir *os.Root) (uint64, uint64, error) {
	f, err := dir.Open(".")
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, 0, err
	}
	return uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), nil
}
