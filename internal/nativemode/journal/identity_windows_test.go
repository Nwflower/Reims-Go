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

func TestBatchOpensMatchingPIDOnce(t *testing.T) {
	pid := uint32(os.Getpid())
	path, err := NormalizedImagePath(pid)
	if err != nil {
		t.Fatal(err)
	}
	ct, ok := ProcessCreateTime100ns(pid)
	if !ok {
		t.Fatal("creation time")
	}
	opens := 0
	open := func(access uint32, inherit bool, target uint32) (windows.Handle, error) {
		if target == pid {
			opens++
		}
		return windows.OpenProcess(access, inherit, target)
	}
	matches, faults, err := findBatch([]string{path, path, path + ".other"}, ct, CurrentTSSessionID(), CurrentUserSID(), open, windows.ProcessIdToSessionId)
	if len(faults) != 0 || err != nil || opens != 1 {
		t.Fatalf("opens=%d err=%v", opens, err)
	}
	for _, id := range matches[path] {
		if id.PID == pid && id.CreateTime100ns == ct {
			return
		}
	}
	t.Fatalf("missing current process: %v", matches)
}

func TestBatchCandidateSessionAndFaultScope(t *testing.T) {
	path, err := NormalizedImagePath(uint32(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	other := path + ".unrelated"
	for _, foreign := range []bool{true, false} {
		calls, opens := 0, 0
		session := func(_ uint32, id *uint32) error {
			calls++
			if calls == 1 {
				*id = 7
				return nil
			}
			if foreign {
				*id = 0
				return nil
			}
			return windows.ERROR_ACCESS_DENIED
		}
		open := func(uint32, bool, uint32) (windows.Handle, error) { opens++; return 0, windows.ERROR_ACCESS_DENIED }
		_, faults, err := findBatch([]string{path, other}, 0, 7, "", open, session)
		if err != nil || calls < 2 || faults[other] != nil {
			t.Fatalf("calls=%d faults=%v err=%v", calls, faults, err)
		}
		if foreign && (opens != 0 || len(faults) != 0) {
			t.Fatalf("foreign session opened: %d %v", opens, faults)
		}
		if !foreign && (opens == 0 || !errors.Is(faults[path], windows.ERROR_ACCESS_DENIED)) {
			t.Fatalf("missing candidate fault: %v", faults)
		}
	}
}
