//go:build !windows

package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// ProcessUID reads the real UID of pid directly from /proc/<pid>/status so
// callers never confuse the target process's owner with the caller's UID.
func ProcessUID(pid uint32) (int, error) {
	if pid == 0 {
		return -1, fmt.Errorf("invalid pid 0")
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				uid, err := strconv.Atoi(fields[1])
				if err != nil {
					return -1, err
				}
				return uid, nil
			}
		}
	}
	return -1, fmt.Errorf("Uid line missing in /proc/%d/status", pid)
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

// BootGeneration returns the Linux boot_id hash or btime when available.
func BootGeneration() int64 {
	raw, err := os.ReadFile("/proc/stat")
	if err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "btime ") {
				if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64); err == nil {
					return v
				}
			}
		}
	}
	return 0
}

// NormalizePath canonicalizes an executable path.
func NormalizePath(p string) string {
	return filepath.Clean(strings.TrimSpace(p))
}

// NormalizedImagePath resolves /proc/<pid>/exe on Linux hosts.
func NormalizedImagePath(pid uint32) (string, error) {
	if pid == 0 {
		return "", fmt.Errorf("invalid pid 0")
	}
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return "", err
	}
	return NormalizePath(target), nil
}

// ProcessCreateTime100ns returns a coarse non-zero process start marker on Unix.
func ProcessCreateTime100ns(pid uint32) (int64, bool) {
	if pid == 0 {
		return 0, false
	}
	st, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	if err != nil {
		return 0, false
	}
	return st.ModTime().UnixNano() / 100, true
}

// ProcessAliveCheck distinguishes confirmed exit (ESRCH -> false, nil) from
// indeterminate permission/stat errors (false, err) so recovery fails closed.
func ProcessAliveCheck(pid uint32, expectedCreateTime100ns int64) (bool, error) {
	if pid == 0 || expectedCreateTime100ns <= 0 {
		return false, fmt.Errorf("invalid process identity pid=%d create_time=%d", pid, expectedCreateTime100ns)
	}
	if err := syscall.Kill(int(pid), 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, fmt.Errorf("kill(0, %d): %w", pid, err)
	}
	ct, ok := ProcessCreateTime100ns(pid)
	if !ok {
		return false, fmt.Errorf("cannot read start time for live pid %d", pid)
	}
	return ct == expectedCreateTime100ns, nil
}

// ProcessAliveWithCreateTime checks process liveness and creation time match.
func ProcessAliveWithCreateTime(pid uint32, expectedCreateTime100ns int64) bool {
	alive, err := ProcessAliveCheck(pid, expectedCreateTime100ns)
	return err == nil && alive
}

// FindProcessesSince scans /proc for processes matching targetImagePath and
// userSID created on or after minCreateTime100ns. Fails closed on /proc read errors.
func FindProcessesSince(targetImagePath string, minCreateTime100ns int64, _ uint32, userSID string) ([]ProcessIdentity, error) {
	want := NormalizePath(targetImagePath)
	if want == "" || want == "." {
		return nil, fmt.Errorf("empty target image path for deduplication")
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read /proc: %w", err)
	}
	var out []ProcessIdentity
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid64, err := strconv.ParseUint(ent.Name(), 10, 32)
		if err != nil || pid64 == 0 {
			continue
		}
		pid := uint32(pid64)
		img, err := NormalizedImagePath(pid)
		if err != nil || img != want {
			continue
		}
		if userSID != "" {
			sid, err := ProcessUserSID(pid)
			if err != nil || sid != userSID {
				continue
			}
		}
		ct, ok := ProcessCreateTime100ns(pid)
		if !ok || (minCreateTime100ns > 0 && ct < minCreateTime100ns) {
			continue
		}
		out = append(out, ProcessIdentity{PID: pid, CreateTime100ns: ct})
	}
	return out, nil
}

// SameUserPipeSDDL is Windows-only and returns an empty string elsewhere.
func SameUserPipeSDDL(string) (string, error) {
	return "", nil
}
