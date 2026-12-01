//go:build !windows

package installer

import "testing"

func lockPOSIXShell(t *testing.T) {
	t.Helper()
}
