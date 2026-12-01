package guesttools

import (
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
