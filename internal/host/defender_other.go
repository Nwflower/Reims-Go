//go:build !windows

package host

import "errors"

func probeDefenderRealtime() bool { return false }

func OpenWindowsSecurityExclusions() error {
	return errors.New("Windows Security is only available on Windows")
}
