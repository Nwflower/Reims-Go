//go:build !windows

package distro

import "os"

// setSparseFile is a no-op on POSIX filesystems where Truncate creates sparse
// holes automatically.
func setSparseFile(_ *os.File) error {
	return nil
}
