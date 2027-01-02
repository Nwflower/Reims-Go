//go:build !windows

package prociso

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"golang.org/x/sys/unix"
)

// linuxStart reads field 22 after the parenthesized comm, which may contain ')'.
func linuxStart(pid uint32) (uint64, bool, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, syscall.ESRCH) {
		// The process exited after its stat file was opened.
		return 0, false, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		if err := syscall.Kill(int(pid), 0); errors.Is(err, syscall.ESRCH) {
			return 0, false, nil
		}
	}
	if err != nil {
		return 0, false, err
	}
	tail := strings.LastIndexByte(string(raw), ')')
	fields := strings.Fields(string(raw[tail+1:]))
	if tail < 0 || len(fields) < 20 {
		return 0, false, fmt.Errorf("invalid stat for pid %d", pid)
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	return ticks, fields[0] != "Z" && fields[0] != "X", err
}

func waitProcessExit(ctx context.Context, pid uint32, createTime uint64, armed chan<- struct{}) error {
	if pid == 0 || int(pid) <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	if runtime.GOOS != "linux" {
		return pollProcess(ctx, func() (bool, error) {
			if createTime != 0 {
				if runtime.GOOS != "darwin" {
					return false, fmt.Errorf("cannot verify process creation time on %s", runtime.GOOS)
				}
				alive, err := journal.ProcessAliveCheck(pid, int64(createTime))
				if err != nil || !alive {
					return false, err
				}
				if armed != nil {
					close(armed)
					armed = nil
				}
				return true, nil
			}
			err := syscall.Kill(int(pid), 0)
			if errors.Is(err, syscall.ESRCH) {
				return false, nil
			}
			if err == nil && armed != nil {
				close(armed)
				armed = nil
			}
			return err == nil, err
		})
	}
	p := &ManagedProcess{PID: pid}
	if armed == nil {
		return p.waitLinuxExit(ctx, createTime, os.Stat)
	}
	return p.waitLinuxArmed(ctx, createTime, os.Stat, armed)
}

func (p *ManagedProcess) waitLinuxExit(ctx context.Context, createTime uint64, stat func(string) (os.FileInfo, error)) error {
	return p.waitLinuxArmed(ctx, createTime, stat, nil)
}

func (p *ManagedProcess) waitLinuxArmed(ctx context.Context, createTime uint64, stat func(string) (os.FileInfo, error), armed chan<- struct{}) error {
	pid := p.PID
	start, alive, err := linuxStart(pid)
	if !alive || err != nil {
		return err
	}
	// Unix journals currently store /proc/PID mtime in 100ns units. Accept
	// that legacy marker as well as native start ticks, then pin the ticks.
	matchesCreateTime := func() (bool, error) {
		if createTime == 0 || createTime == start {
			return true, nil
		}
		st, err := stat(fmt.Sprintf("/proc/%d", pid))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return uint64(st.ModTime().UnixNano()/100) == createTime, nil
	}
	if ok, err := matchesCreateTime(); err != nil || !ok {
		return err
	}
	same := func() (bool, error) {
		now, alive, err := linuxStart(pid)
		if err != nil || !alive || now != start {
			return false, err
		}
		ok, err := matchesCreateTime()
		if err == nil && ok && armed != nil {
			close(armed)
			armed = nil
		}
		return ok, err
	}
	// FindProcess uses pidfd_open on Linux. WithHandle pins the pidfd until
	// poll returns and reports ErrNoHandle on kernels without pidfd support.
	proc, err := os.FindProcess(int(pid))
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		return pollProcess(ctx, same)
	}
	if err != nil {
		return err
	}
	defer proc.Release()
	var waitErr error
	err = proc.WithHandle(func(fd uintptr) {
		if ok, e := same(); e != nil || !ok {
			waitErr = e
			return
		}
		waitErr = waitPIDFD(ctx, int(fd))
	})
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	if errors.Is(err, os.ErrNoHandle) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		return pollProcess(ctx, same)
	}
	if err != nil {
		return err
	}
	return waitErr
}

func waitPIDFD(ctx context.Context, fd int) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer w.Close()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); _ = w.Close() })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(r.Fd()), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("unexpected process poll events: %v", fds)
	}
}

func pollProcess(ctx context.Context, alive func() (bool, error)) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if ok, err := alive(); err != nil || !ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
