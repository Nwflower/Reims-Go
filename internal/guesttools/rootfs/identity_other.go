//go:build !windows && !unix

package rootfs

import (
	"errors"
	"os"
)

// SharedDirectoryID returns ErrUnsupported on platforms without volume/inode IDs.
func SharedDirectoryID(*os.File) (string, error) {
	return "", errors.ErrUnsupported
}
