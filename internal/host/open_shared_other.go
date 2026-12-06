//go:build !windows

package host

import "os"

// OpenFileSharedRead opens a file for reading.
func OpenFileSharedRead(path string) (*os.File, error) {
	return os.Open(path)
}
