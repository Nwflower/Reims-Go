//go:build !windows

package cli

import (
	"errors"
)

// Off Windows direct VM starts remain local. Existing Cores still accept
// close and second-instance RPCs, with no legacy window fallback.
const windowHandoffWorks = false

func findWindow() uintptr { return 0 }

func allowForeground(uint32) {}

func legacyHandoff([]string) (bool, error) { return false, nil }

func WindowForUpdate() uint32 { return 0 }

func windowPID(uintptr) uint32 { return 0 }

func spawnWindow([]string) error { return errors.ErrUnsupported }

func spawnDetachedCLI([]string) error { return errors.ErrUnsupported }
