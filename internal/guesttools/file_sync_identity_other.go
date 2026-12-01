//go:build !windows && !unix

package guesttools

import (
	"errors"
	"os"
)

func sharedDirectoryID(*os.File) (string, error) {
	return "", errors.ErrUnsupported
}
