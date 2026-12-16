package applevz

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func verifySignature(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", path)
	var stderr outputTail
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return commandError(ctx, err, &stderr)
	}
	return nil
}

const safeOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func sharedFile(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || st.Nlink != 1
}

func tryStatusLock(file *os.File) (bool, error) {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return false, nil
	}
	return err == nil, err
}

func detachRunner(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func interruptInstaller(process *os.Process) error {
	if err := process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	// A successful atomic publication wins over a racing cancellation. A
	// cancelled installer still exits nonzero and its context error is retained.
	return os.ErrProcessDone
}
