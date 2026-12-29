//go:build windows

package journal

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestFindProcessesSinceUnknownCandidate(t *testing.T) {
	img, err := NormalizedImagePath(uint32(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range []error{windows.ERROR_ACCESS_DENIED, windows.ERROR_GEN_FAILURE, windows.ERROR_NOT_FOUND} {
		open := func(uint32, bool, uint32) (windows.Handle, error) { return 0, fault }
		matches, err := findProcessesSince(img, 0, CurrentTSSessionID(), CurrentUserSID(), open)
		if fault == windows.ERROR_NOT_FOUND {
			if err != nil || len(matches) != 0 {
				t.Fatalf("vanished process: %v %v", matches, err)
			}
		} else if !errors.Is(err, fault) || len(matches) != 0 {
			t.Fatalf("query failure %v reported as %v %v", fault, matches, err)
		}
	}
}

func TestKernelBootGeneration(t *testing.T) {
	const boot = 116444736000000000 + 123456789
	if kernelBootGeneration(1, boot) != 0 || kernelBootGeneration(0, 0) != 0 || kernelBootGeneration(0, boot) != 12 {
		t.Fatal("boot generation must come from a successful, valid kernel timestamp")
	}
}
