//go:build windows

package reimsos

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

func ResolveVolumeGUID(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return volumeFromHandle(f)
}

func volumeFromHandle(f *os.File) (string, error) {
	const volumeNameGUID = 1
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), volumeNameGUID)
	runtime.KeepAlive(f)
	if err != nil {
		return "", err
	}
	if n == 0 || n >= uint32(len(buf)) {
		return "", fmt.Errorf("invalid final path length %d", n)
	}
	name := strings.ToLower(windows.UTF16ToString(buf[:n]))
	prefix, _, ok := strings.Cut(name, `}\`)
	if !ok || !strings.HasPrefix(prefix, `\\?\volume{`) {
		return "", fmt.Errorf("missing volume GUID for %s", f.Name())
	}
	return prefix + `}\`, nil
}

func SystemDriveVolumeGUID() (string, error) {
	dir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return "", err
	}
	return ResolveVolumeGUID(filepath.VolumeName(dir) + `\`)
}
