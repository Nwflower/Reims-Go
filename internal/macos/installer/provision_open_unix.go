//go:build !windows

package installer

import (
	"crypto/rand"
	"encoding/hex"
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

func uniqueWipeStagingName() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return ".reims-go-provision-wiping-" + hex.EncodeToString(b[:])
}

type unixWipedHandle struct {
	file       *os.File
	stagedName string
	origName   string
}

func openProvisionRegularForWipe(root *os.Root, vmDir, name string) (*os.File, os.FileInfo, string, error) {
	dirFile, err := openDirFD(root)
	if err != nil {
		return nil, nil, "", err
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())

	linfo, lerr := root.Lstat(name)
	if lerr != nil {
		return nil, nil, "", lerr
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, "", errProvisionSymlink
	}
	if !linfo.Mode().IsRegular() {
		return nil, nil, "", errProvisionNotRegular
	}

	// Atomically move the provisioning image to a unique private sibling name
	// before wiping so cleanup can never unlink a replacement image published
	// concurrently under the original name.
	staged := uniqueWipeStagingName()
	if err := unix.Renameat(dirFD, name, dirFD, staged); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, "", os.ErrNotExist
		}
		return nil, nil, "", err
	}
	restoreIfAbsent := func() {
		if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			_ = unix.Renameat(dirFD, staged, dirFD, name)
		}
	}

	f, err := openAtNoFollow(dirFD, vmDir, staged, unix.O_WRONLY, 0)
	if errors.Is(err, unix.EACCES) || errors.Is(err, os.ErrPermission) {
		rf, rerr := openAtNoFollow(dirFD, vmDir, staged, unix.O_RDONLY, 0)
		if errors.Is(rerr, errProvisionSymlink) {
			_ = unix.Unlinkat(dirFD, staged, 0)
			return nil, nil, "", errProvisionSymlink
		}
		if errors.Is(rerr, errProvisionNotRegular) {
			restoreIfAbsent()
			return nil, nil, "", errProvisionNotRegular
		}
		if rerr == nil {
			if st, serr := rf.Stat(); serr == nil && st.Mode().IsRegular() {
				_ = rf.Chmod(0o600)
			}
			_ = rf.Close()
			f, err = openAtNoFollow(dirFD, vmDir, staged, unix.O_WRONLY, 0)
		}
	}
	if err != nil {
		if errors.Is(err, errProvisionSymlink) {
			_ = unix.Unlinkat(dirFD, staged, 0)
			return nil, nil, "", errProvisionSymlink
		}
		restoreIfAbsent()
		return nil, nil, "", err
	}
	st, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		restoreIfAbsent()
		return nil, nil, "", serr
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		restoreIfAbsent()
		return nil, nil, "", errProvisionNotRegular
	}
	return f, st, staged, nil
}

func abortWipeProvisionFile(root *os.Root, f *os.File, stagedName, origName string) {
	if f != nil {
		_ = f.Close()
	}
	if stagedName == "" || stagedName == origName {
		return
	}
	dirFile, err := openDirFD(root)
	if err != nil {
		return
	}
	defer func() { _ = dirFile.Close() }()
	if _, err := root.Lstat(origName); errors.Is(err, os.ErrNotExist) {
		_ = unix.Renameat(int(dirFile.Fd()), stagedName, int(dirFile.Fd()), origName)
	}
}

func removeWipedProvisionFile(root *os.Root, f *os.File, _ os.FileInfo, stagedName string) error {
	dirFile, err := openDirFD(root)
	if err != nil {
		_ = f.Close()
		return err
	}
	defer func() { _ = dirFile.Close() }()

	unlinkErr := unix.Unlinkat(int(dirFile.Fd()), stagedName, 0)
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
