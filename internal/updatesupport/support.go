// Package updatesupport reports whether the running binary supports automatic updates.
package updatesupport

import (
	"errors"
	"fmt"
	"runtime"
)

// ErrDevBuild is returned by Supported for `wails dev` builds, whose
// executable is the developer's build output, not an installed copy.
var ErrDevBuild = errors.New("in-app update is disabled in development builds")

// Supported reports whether this build can update itself.
func Supported() error {
	if DevBuild {
		return ErrDevBuild
	}
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return fmt.Errorf("in-app update is only supported on Windows AMD64")
	}
	return nil
}
