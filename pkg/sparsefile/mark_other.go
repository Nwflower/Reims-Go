//go:build !windows

package sparsefile

import "os"

// Mark is a no-op on POSIX filesystems where Truncate creates sparse
// holes automatically.
func Mark(_ *os.File) error {
	return nil
}
