//go:build !windows

package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openProvisionDirFD(vmDir string) (int, bool, error) {
	dirfd, err := unix.Open(filepath.Clean(vmDir), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return -1, false, nil
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return -1, false, fmt.Errorf("%w: VM directory %s is not a real directory: %w", errProvisionUnsafeFile, vmDir, err)
		}
		return -1, false, err
	}
	return dirfd, true, nil
}

func verifyExclusiveUnixFD(fd int, path string) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return unix.Stat_t{}, fmt.Errorf("inspect provisioning file %s: %w", path, err)
	}
	if (st.Mode & unix.S_IFMT) != unix.S_IFREG {
		return unix.Stat_t{}, fmt.Errorf("%w: %s is not a regular file", errProvisionUnsafeFile, path)
	}
	if uint64(st.Nlink) != 1 {
		return unix.Stat_t{}, fmt.Errorf("%w: %s has %d hard links", errProvisionUnsafeFile, path, uint64(st.Nlink))
	}
	return st, nil
}

func clearUnixReadOnlyIfExclusive(dirfd int, name, path string) error {
	rofd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) {
			return fmt.Errorf("%w: %s is a symlink", errProvisionUnsafeFile, path)
		}
		return err
	}
	defer unix.Close(rofd)

	if _, err := verifyExclusiveUnixFD(rofd, path); err != nil {
		return err
	}
	return unix.Fchmod(rofd, 0o600)
}

func writeProvisionMarkerAt(dirfd int, vmDir, name string) error {
	p := filepath.Join(vmDir, name)
	fd, err := unix.Openat(dirfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENXIO) {
			return fmt.Errorf("%w: marker %s is not a regular file", errProvisionUnsafeFile, p)
		}
		return err
	}
	defer unix.Close(fd)

	if _, err := verifyExclusiveUnixFD(fd, p); err != nil {
		return err
	}
	if err := unix.Ftruncate(fd, 0); err != nil {
		return err
	}
	_, err = unix.Write(fd, []byte("1\n"))
	return err
}

func unlinkProvisionMarkerAt(dirfd int, name string) {
	_ = unix.Unlinkat(dirfd, name, 0)
}

func secureRemoveProvisionImageOS(vmDir string) error {
	dirfd, exists, err := openProvisionDirFD(vmDir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	defer unix.Close(dirfd)

	p := ProvisionImagePath(vmDir)
	openForWrite := func() (int, error) {
		return unix.Openat(dirfd, ProvisionImageFilename, unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	}
	fd, err := openForWrite()
	if err != nil && (errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)) {
		if chmodErr := clearUnixReadOnlyIfExclusive(dirfd, ProvisionImageFilename, p); chmodErr != nil {
			if errors.Is(chmodErr, errProvisionUnsafeFile) {
				return chmodErr
			}
			unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
			unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
			_ = writeProvisionMarkerAt(dirfd, vmDir, provisionWipePendingFilename)
			return fmt.Errorf("make provisioning image writable: %w", chmodErr)
		}
		fd, err = openForWrite()
	}
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
			unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
			unlinkProvisionMarkerAt(dirfd, provisionWipePendingFilename)
			return nil
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENXIO) {
			return fmt.Errorf("%w: %s is not a regular file", errProvisionUnsafeFile, p)
		}
		return fmt.Errorf("open provisioning image for secure wipe: %w", err)
	}

	st, verifyErr := verifyExclusiveUnixFD(fd, p)
	if verifyErr != nil {
		_ = unix.Close(fd)
		return verifyErr
	}

	f := os.NewFile(uintptr(fd), p)
	if err := zeroFillFile(f, st.Size); err != nil {
		_ = f.Close()
		unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
		unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
		_ = writeProvisionMarkerAt(dirfd, vmDir, provisionWipePendingFilename)
		return err
	}

	var cur unix.Stat_t
	statErr := unix.Fstatat(dirfd, ProvisionImageFilename, &cur, unix.AT_SYMLINK_NOFOLLOW)
	closeErr := f.Close()
	if closeErr != nil {
		unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
		unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
		_ = writeProvisionMarkerAt(dirfd, vmDir, provisionWipePendingFilename)
		return fmt.Errorf("close wiped provisioning image: %w", closeErr)
	}
	if statErr != nil {
		if !errors.Is(statErr, unix.ENOENT) {
			unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
			unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
			_ = writeProvisionMarkerAt(dirfd, vmDir, provisionWipePendingFilename)
			return statErr
		}
	} else if cur.Dev != st.Dev || cur.Ino != st.Ino {
		return fmt.Errorf("provisioning image %s changed during secure wipe", p)
	} else {
		if err := unix.Unlinkat(dirfd, ProvisionImageFilename, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
			unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
			_ = writeProvisionMarkerAt(dirfd, vmDir, provisionWipePendingFilename)
			return err
		}
	}

	unlinkProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
	unlinkProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
	unlinkProvisionMarkerAt(dirfd, provisionWipePendingFilename)
	return nil
}

func writeSafeProvisionMarker(vmDir, name string) error {
	dirfd, exists, err := openProvisionDirFD(vmDir)
	if err != nil || !exists {
		return err
	}
	defer unix.Close(dirfd)
	return writeProvisionMarkerAt(dirfd, vmDir, name)
}

func removeSafeProvisionMarker(vmDir, name string) error {
	dirfd, exists, err := openProvisionDirFD(vmDir)
	if err != nil || !exists {
		return err
	}
	defer unix.Close(dirfd)
	err = unix.Unlinkat(dirfd, name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}
