//go:build !windows

package installer

import (
	"errors"
	"os"
	"syscall"
)

func openProvisionRegularWrite(root *os.Root, _ string, name string) (*os.File, os.FileInfo, error) {
	flags := os.O_WRONLY | syscall.O_NOFOLLOW
	f, err := root.OpenFile(name, flags, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, nil, errProvisionSymlink
	}
	if errors.Is(err, syscall.EISDIR) {
		return nil, nil, errProvisionNotRegular
	}
	if errors.Is(err, os.ErrPermission) {
		rf, rerr := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if errors.Is(rerr, syscall.ELOOP) {
			return nil, nil, errProvisionSymlink
		}
		if rerr == nil {
			if st, serr := rf.Stat(); serr == nil && st.Mode().IsRegular() {
				_ = rf.Chmod(0o600)
			}
			_ = rf.Close()
			f, err = root.OpenFile(name, flags, 0)
			if errors.Is(err, syscall.ELOOP) {
				return nil, nil, errProvisionSymlink
			}
			if errors.Is(err, syscall.EISDIR) {
				return nil, nil, errProvisionNotRegular
			}
		}
	}
	if err != nil {
		return nil, nil, err
	}
	st, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		return nil, nil, serr
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errProvisionNotRegular
	}
	return f, st, nil
}

func openProvisionMarkerWrite(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	st, serr := f.Stat()
	if serr != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		if serr != nil {
			return nil, serr
		}
		return nil, errProvisionNotRegular
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
