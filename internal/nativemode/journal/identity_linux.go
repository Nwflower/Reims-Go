//go:build linux

package journal

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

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

// BootGeneration returns the Linux btime when available.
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

// Keep the same /proc directory timestamp used by existing WAL identities.
func processStart(pid uint32) (int64, error) {
	if pid == 0 {
		return 0, errors.New("invalid pid 0")
	}
	st, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	if err != nil {
		return 0, err
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	// Reading an already opened stat file fails with ESRCH once the process is gone.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return 0, os.ErrNotExist
	}
	if err == nil {
		if tail := strings.LastIndexByte(string(raw), ')'); tail >= 0 {
			fields := strings.Fields(string(raw[tail+1:]))
			if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
				return 0, os.ErrNotExist
			}
		}
	}
	return st.ModTime().UnixNano() / 100, nil
}

func FindProcessesSinceBatch(paths []string, minCreateTime100ns int64, _ uint32, userSID string) (map[string][]ProcessIdentity, map[string]error, error) {
	out := make(map[string][]ProcessIdentity, len(paths))
	for _, path := range paths {
		path = NormalizePath(path)
		if path == "." {
			return nil, nil, errors.New("empty target image path for deduplication")
		}
		out[path] = nil
	}
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, nil, fmt.Errorf("read /proc: %w", err)
	}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid64, err := strconv.ParseUint(ent.Name(), 10, 32)
		if err != nil || pid64 == 0 {
			continue
		}
		pid := uint32(pid64)
		sid, err := ProcessUserSID(pid)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("inspect UID %d: %w", pid, err)
		}
		if userSID != "" && sid != userSID {
			continue
		}
		img, err := NormalizedImagePath(pid)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("inspect image %d: %w", pid, err)
		}
		if _, ok := out[img]; !ok {
			continue
		}
		ct, err := processStart(pid)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("inspect start %d: %w", pid, err)
		}
		if ct < minCreateTime100ns {
			continue
		}
		out[img] = append(out[img], ProcessIdentity{PID: pid, CreateTime100ns: ct})
	}
	return out, nil, nil
}
