//go:build !windows

package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// NowFileTime100ns returns UTC time in 100-nanosecond ticks on non-Windows hosts.
func NowFileTime100ns() int64 {
	return time.Now().UnixNano() / 100
}

// CurrentTSSessionID returns 0 on non-Windows platforms.
func CurrentTSSessionID() uint32 { return 0 }

// ProcessTSSessionID returns 0 on non-Windows platforms.
func ProcessTSSessionID(uint32) uint32 { return 0 }

// CurrentUserSID returns a deterministic uid identifier on non-Windows hosts.
func CurrentUserSID() string {
	return fmt.Sprintf("uid:%d", os.Getuid())
}

// ProcessUserSID returns the target process's actual uid identifier on Unix hosts.
func ProcessUserSID(pid uint32) (string, error) {
	uid, err := ProcessUID(pid)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("uid:%d", uid), nil
}

// CurrentLogonLUID returns the XDG session ID or uid scope on non-Windows hosts.
func CurrentLogonLUID() string {
	if sid := strings.TrimSpace(os.Getenv("XDG_SESSION_ID")); sid != "" {
		return sid
	}
	return CurrentUserSID()
}

// NormalizePath canonicalizes an executable path.
func NormalizePath(p string) string {
	return filepath.Clean(strings.TrimSpace(p))
}

func ProcessCreateTime100ns(pid uint32) (int64, bool) {
	ct, err := processStart(pid)
	return ct, err == nil
}

// ProcessAliveCheck distinguishes confirmed exit (ESRCH / zombie -> false, nil)
// from indeterminate permission/stat errors (false, err) so recovery fails closed.
func ProcessAliveCheck(pid uint32, expectedCreateTime100ns int64) (bool, error) {
	if pid == 0 || expectedCreateTime100ns <= 0 {
		return false, fmt.Errorf("invalid process identity pid=%d create_time=%d", pid, expectedCreateTime100ns)
	}
	var startErr error
	// A process may exit between the two queries. Linux then reports ESRCH and
	// Darwin briefly reports EIO while the process leaves its tables, so query
	// again before treating the identity as indeterminate.
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		if err := syscall.Kill(int(pid), 0); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return false, nil
			}
			return false, fmt.Errorf("kill(0, %d): %w", pid, err)
		}
		ct, err := processStart(pid)
		if err == nil {
			return ct == expectedCreateTime100ns, nil
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		startErr = err
	}
	return false, fmt.Errorf("cannot read start time for live pid %d: %w", pid, startErr)
}

// FindProcessesSince scans processes matching targetImagePath and userSID
// created on or after minCreateTime100ns.
func FindProcessesSince(targetImagePath string, minCreateTime100ns int64, _ uint32, userSID string) ([]ProcessIdentity, error) {
	index, _, err := FindProcessesSinceBatch([]string{targetImagePath}, minCreateTime100ns, 0, userSID)
	return index[NormalizePath(targetImagePath)], err
}

// SameUserPipeSDDL is Windows-only and returns an empty string elsewhere.
func SameUserPipeSDDL(string) (string, error) {
	return "", nil
}
