package guesttools

import (
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/testutil/shelllock"
)

func lockShellFixture(t *testing.T) {
	t.Helper()
	release, err := shelllock.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// The serial parent owns the cross-process MSYS mutex until all its children
// finish. Only children with private working directories and command-local
// environments can share it. Bound concurrent fork trees even on large hosts.
var shellSlots = make(chan struct{}, 3)

func parallelShellFixture(t *testing.T) {
	t.Helper()
	t.Parallel()
	if runtime.GOOS == "windows" {
		shellSlots <- struct{}{}
		t.Cleanup(func() { <-shellSlots })
	}
}
