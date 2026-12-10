//go:build !windows

package reims

import "path/filepath"

func prepareCanonicalPath(path string) string {
	return path
}

func evalVMPathSymlinks(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
