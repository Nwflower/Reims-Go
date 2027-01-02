//go:build !windows

package fyrun

import "os"

// Probe.Run rejects non-Windows hosts before opening any guest files.
func holdReadOnly(path string) (*os.File, error) { return nil, os.ErrInvalid }
