//go:build !windows

package host

import "errors"

func CanCopyFileToClipboard() bool { return false }

func CopyFileToClipboard(_ string) error {
	return errors.New("copying files to the clipboard is unavailable on this platform")
}
