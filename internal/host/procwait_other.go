//go:build !windows && !linux

package host

import (
	"context"
	"errors"
)

// ErrOtherProcess: the PID now names a process other than the one expected.
var ErrOtherProcess = errors.New("pid belongs to another process")

// WaitProcessExit is not implemented off Windows and Linux; callers fall back to polling.
func WaitProcessExit(ctx context.Context, pid uint32, imageSuffix string) error {
	return errors.ErrUnsupported
}
