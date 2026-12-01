//go:build !windows

package reims

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func lockVMFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrVMOperationBusy
	}
	return err
}

func mediaFileID(path string, info os.FileInfo) (uint64, uint64, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("file identity unavailable for %s", path)
	}
	return uint64(st.Dev), uint64(st.Ino), nil
}
