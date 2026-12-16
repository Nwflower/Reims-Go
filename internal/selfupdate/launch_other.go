//go:build !windows

package selfupdate

import "errors"

// launch is Windows-only; see Supported.
func launch(string, []string) (bool, error) {
	return false, errors.New("in-app update is only supported on Windows")
}
