//go:build !windows

package reims

import "path/filepath"

func evalVMPathSymlinks(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
