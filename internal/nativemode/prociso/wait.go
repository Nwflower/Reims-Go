package prociso

import "context"

// WaitProcessExit waits for the original process without reaping or signaling it.
func WaitProcessExit(ctx context.Context, pid uint32, createTime uint64) error {
	return WaitProcessExitArmed(ctx, pid, createTime, nil)
}

// WaitProcessExitArmed closes armed once the waiter has bound the original
// process identity. An already-exited or reused PID returns without arming.
func WaitProcessExitArmed(ctx context.Context, pid uint32, createTime uint64, armed chan<- struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return waitProcessExit(ctx, pid, createTime, armed)
}
