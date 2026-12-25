//go:build linux

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const waitSliceMs = 200

// ErrOtherProcess: the PID now names a process other than the one expected.
var ErrOtherProcess = errors.New("pid belongs to another process")

// WaitProcessExit blocks until process pid exits and returns nil, or returns
// ctx.Err() once ctx ends. A process already gone counts as exited. When
// imageSuffix is set the process image path must end with it; a trailing
// ".exe" is ignored so Windows-oriented callers still match Linux QEMU.
func WaitProcessExit(ctx context.Context, pid uint32, imageSuffix string) error {
	if pid == 0 {
		return errors.New("no pid")
	}
	if !processExists(pid) {
		return nil
	}
	if imageSuffix != "" {
		ok, err := processImageMatches(pid, imageSuffix)
		if err != nil {
			if !processExists(pid) {
				return nil
			}
			if errors.Is(err, os.ErrPermission) {
				return ErrOtherProcess
			}
			return err
		}
		if !ok {
			return ErrOtherProcess
		}
	}

	fd, err := unix.PidfdOpen(int(pid), 0)
	if err != nil {
		if errors.Is(err, unix.ESRCH) || !processExists(pid) {
			return nil
		}
		return waitProcessPoll(ctx, pid, imageSuffix)
	}
	defer unix.Close(fd)

	for {
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(pfd, waitSliceMs)
		if err != nil && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("wait for process %d: %w", pid, err)
		}
		if pfd[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func waitProcessPoll(ctx context.Context, pid uint32, imageSuffix string) error {
	for {
		if !processExists(pid) {
			return nil
		}
		if imageSuffix != "" {
			ok, err := processImageMatches(pid, imageSuffix)
			if err != nil {
				if !processExists(pid) {
					return nil
				}
				if errors.Is(err, os.ErrPermission) {
					return ErrOtherProcess
				}
				return err
			}
			if !ok {
				return ErrOtherProcess
			}
		}
		timer := time.NewTimer(time.Duration(waitSliceMs) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func processExists(pid uint32) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

func processImageMatches(pid uint32, imageSuffix string) (bool, error) {
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false, fmt.Errorf("image name of process %d: %w", pid, err)
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	return imagePathMatches(exe, imageSuffix), nil
}

func imagePathMatches(exe, imageSuffix string) bool {
	exeLower := strings.ToLower(exe)
	base := strings.ToLower(filepath.Base(exe))
	suffix := strings.ToLower(imageSuffix)
	if strings.HasSuffix(exeLower, suffix) || base == suffix {
		return true
	}
	if trimmed, ok := strings.CutSuffix(suffix, ".exe"); ok {
		return strings.HasSuffix(exeLower, trimmed) || base == trimmed
	}
	return false
}
