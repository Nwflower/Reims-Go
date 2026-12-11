//go:build !windows

package installer

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openDirFD(root *os.Root) (*os.File, error) {
	return root.Open(".")
}

func openAtNoFollow(dirFD int, vmDir, name string, flags int, mode uint32) (*os.File, error) {
	// Include O_NONBLOCK so a FIFO at the target path cannot hang before file
	// type validation runs.
	fd, err := unix.Openat(dirFD, name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, mode)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, errProvisionSymlink
		}
		if errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENXIO) {
			return nil, errProvisionNotRegular
		}
		if errors.Is(err, unix.ENOENT) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(vmDir, name)), nil
}

func openProvisionRegularForWipe(root *os.Root, vmDir, name string) (*os.File, os.FileInfo, error) {
	dirFile, err := openDirFD(root)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())

	f, err := openAtNoFollow(dirFD, vmDir, name, unix.O_WRONLY, 0)
	if errors.Is(err, unix.EACCES) || errors.Is(err, os.ErrPermission) {
		rf, rerr := openAtNoFollow(dirFD, vmDir, name, unix.O_RDONLY, 0)
		if errors.Is(rerr, errProvisionSymlink) || errors.Is(rerr, errProvisionNotRegular) {
			return nil, nil, rerr
		}
		if rerr == nil {
			if st, serr := rf.Stat(); serr == nil && st.Mode().IsRegular() {
				_ = rf.Chmod(0o600)
			}
			_ = rf.Close()
			f, err = openAtNoFollow(dirFD, vmDir, name, unix.O_WRONLY, 0)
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

func removeWipedProvisionFile(root *os.Root, f *os.File, name string) error {
	dirFile, err := openDirFD(root)
	if err != nil {
		_ = f.Close()
		return err
	}
	defer func() { _ = dirFile.Close() }()

	unlinkErr := unix.Unlinkat(int(dirFile.Fd()), name, 0)
	closeErr := f.Close()
	if unlinkErr != nil && !errors.Is(unlinkErr, unix.ENOENT) {
		return unlinkErr
	}
	return closeErr
}

func openProvisionMarkerWrite(root *os.Root, vmDir, name string) (*os.File, error) {
	dirFile, err := openDirFD(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dirFile.Close() }()

	f, err := openAtNoFollow(int(dirFile.Fd()), vmDir, name, unix.O_CREAT|unix.O_WRONLY, 0o600)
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
