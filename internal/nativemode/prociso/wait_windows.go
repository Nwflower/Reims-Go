package prociso

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// WaitProcessExit waits for the original process without terminating or reaping it.
func WaitProcessExit(ctx context.Context, pid uint32, createTime uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(h)
	if createTime != 0 {
		var ct, exit, kernel, user windows.Filetime
		if err := windows.GetProcessTimes(h, &ct, &exit, &kernel, &user); err != nil {
			return fmt.Errorf("GetProcessTimes(%d): %w", pid, err)
		}
		if uint64(ct.HighDateTime)<<32|uint64(ct.LowDateTime) != createTime {
			return nil
		}
	}
	wake, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fmt.Errorf("create process wait event: %w", err)
	}
	defer windows.CloseHandle(wake)
	done, joined := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-ctx.Done():
			_ = windows.SetEvent(wake)
		case <-done:
		}
	}()
	index, err := windows.WaitForMultipleObjects([]windows.Handle{h, wake}, false, windows.INFINITE)
	close(done)
	<-joined
	if err != nil {
		return fmt.Errorf("wait for pid %d: %w", pid, err)
	}
	switch index {
	case windows.WAIT_OBJECT_0:
		return nil
	case windows.WAIT_OBJECT_0 + 1:
		return ctx.Err()
	default:
		return fmt.Errorf("unexpected process wait result %#x", index)
	}
}
