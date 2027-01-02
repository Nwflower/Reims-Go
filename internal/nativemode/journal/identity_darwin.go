//go:build darwin

package journal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// BSD SZOMB process state value in kinfo_proc.kp_proc.p_stat.
const darwinZombieStat = 5

func darwinKinfoProc(pid uint32) (*unix.KinfoProc, error) {
	if pid == 0 {
		return nil, errors.New("invalid pid 0")
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	if kp == nil || kp.Proc.P_pid != int32(pid) || kp.Proc.P_stat == darwinZombieStat {
		return nil, os.ErrNotExist
	}
	return kp, nil
}

// ProcessUID reads the effective/real UID of pid from sysctl kern.proc.pid.
func ProcessUID(pid uint32) (int, error) {
	kp, err := darwinKinfoProc(pid)
	if err != nil {
		return -1, err
	}
	return int(kp.Eproc.Ucred.Uid), nil
}

// BootGeneration returns the macOS boot timestamp from kern.boottime.
func BootGeneration() int64 {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err == nil && tv != nil && tv.Sec > 0 {
		return tv.Sec
	}
	return 0
}

func resolveDarwinPath(p string) string {
	p = NormalizePath(p)
	if real, err := filepath.EvalSymlinks(p); err == nil && real != "" {
		return NormalizePath(real)
	}
	return p
}

// NormalizedImagePath resolves the executable path for pid on macOS.
func NormalizedImagePath(pid uint32) (string, error) {
	if pid == 0 {
		return "", fmt.Errorf("invalid pid 0")
	}
	if pid == uint32(os.Getpid()) {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			return resolveDarwinPath(exe), nil
		}
	}
	out, err := exec.Command("/bin/ps", "-o", "comm=", "-p", strconv.FormatUint(uint64(pid), 10)).Output()
	if err != nil {
		if _, kErr := darwinKinfoProc(pid); errors.Is(kErr, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	comm := strings.TrimSpace(string(out))
	if comm == "" {
		return "", os.ErrNotExist
	}
	return resolveDarwinPath(comm), nil
}

func processStart(pid uint32) (int64, error) {
	kp, err := darwinKinfoProc(pid)
	if err != nil {
		return 0, err
	}
	ct := kp.Proc.P_starttime.Nano() / 100
	if ct <= 0 {
		return 0, fmt.Errorf("missing start time for pid %d", pid)
	}
	return ct, nil
}

func FindProcessesSinceBatch(paths []string, minCreateTime100ns int64, _ uint32, userSID string) (map[string][]ProcessIdentity, map[string]error, error) {
	out := make(map[string][]ProcessIdentity, len(paths))
	byResolved := make(map[string][]string, len(paths))
	for _, raw := range paths {
		clean := NormalizePath(raw)
		if clean == "." {
			return nil, nil, errors.New("empty target image path for deduplication")
		}
		if _, seen := out[clean]; !seen {
			out[clean] = nil
			resolved := resolveDarwinPath(clean)
			byResolved[resolved] = append(byResolved[resolved], clean)
		}
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, nil, fmt.Errorf("sysctl kern.proc.all: %w", err)
	}
	for i := range procs {
		kp := &procs[i]
		if kp.Proc.P_pid <= 0 || kp.Proc.P_stat == darwinZombieStat {
			continue
		}
		if userSID != "" && fmt.Sprintf("uid:%d", kp.Eproc.Ucred.Uid) != userSID {
			continue
		}
		ct := kp.Proc.P_starttime.Nano() / 100
		if ct <= 0 || ct < minCreateTime100ns {
			continue
		}
		pid := uint32(kp.Proc.P_pid)
		img, err := NormalizedImagePath(pid)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			continue
		}
		targets, ok := byResolved[img]
		if !ok {
			continue
		}
		id := ProcessIdentity{PID: pid, CreateTime100ns: ct}
		for _, key := range targets {
			out[key] = append(out[key], id)
		}
	}
	return out, nil, nil
}
