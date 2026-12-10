//go:build windows

package runtime

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func runtimeRootPath(path string) (string, error) {
	// EvalSymlinks can leave Windows junctions unresolved.
	dir, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve runtime root", Path: path, Err: err}
		}
		if n < uint32(len(buf)) {
			resolved := windows.UTF16ToString(buf[:n])
			if unc, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
				return `\\` + unc, nil
			}
			return strings.TrimPrefix(resolved, `\\?\`), nil
		}
		buf = make([]uint16, n+1)
	}
}
