//go:build windows

package reims

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
)

func evalVMPathSymlinks(path string) (string, error) {
	volume := filepath.VolumeName(path)
	resolved := volume + `\`
	components := strings.Split(path[len(volume):], `\`)
	if !slices.Contains(components, "..") {
		return finalVMPath(path)
	}
	for _, component := range components {
		switch component {
		case "", ".":
		case "..":
			real, err := finalVMPath(resolved)
			if err != nil {
				return "", err
			}
			resolved = filepath.Dir(real)
		default:
			resolved = resolveVMConfigPath(resolved, component)
		}
	}
	return finalVMPath(resolved)
}

func finalVMPath(path string) (string, error) {
	ptr, err := windowsDiskPath(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			name := windows.UTF16ToString(buf[:n])
			if unc, ok := strings.CutPrefix(name, `\\?\UNC\`); ok {
				return `\\` + unc, nil
			}
			return strings.TrimPrefix(name, `\\?\`), nil
		}
		buf = make([]uint16, n)
	}
}
