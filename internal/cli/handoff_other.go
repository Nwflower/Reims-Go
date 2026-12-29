//go:build !windows

package cli

import (
	"context"
	"errors"
)

// Off Windows direct VM starts remain local. Existing Cores still accept
// close and second-instance RPCs, with no legacy window fallback.
const windowHandoffWorks = false

func findWindow() uintptr { return 0 }

func allowForeground(uint32) {}

func legacyHandoff([]string, uint32) (bool, error) { return false, nil }

func WindowForUpdate() uint32 { return 0 }

func windowPID(uintptr) uint32 { return 0 }

func sendToWindow(_ uintptr, args []string, _ uint32) error {
	sent, err := ForwardSecondInstance(context.Background(), args)
	if !sent && err == nil {
		return errors.ErrUnsupported
	}
	return err
}

func spawnWindow([]string) error { return errors.ErrUnsupported }

func spawnDetachedCLI([]string) error { return errors.ErrUnsupported }
