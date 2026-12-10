//go:build !windows

package runtime

import "path/filepath"

func runtimeRootPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
