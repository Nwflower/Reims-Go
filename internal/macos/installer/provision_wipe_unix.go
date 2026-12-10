//go:build !windows

package installer

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openProvisionDirFD(vmDir string, expected *ProvisionFileState) (int, error) {
	dirfd, err := unix.Open(filepath.Clean(vmDir), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		if expected != nil && expected.Exists {
			return -1, fmt.Errorf("%w: %s", errProvisionChanged, vmDir)
		}
		return -1, nil
	}
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return -1, fmt.Errorf("%w: VM directory %s is not a real directory: %w", errProvisionUnsafeFile, vmDir, err)
	}
	if err != nil {
		return -1, err
	}
	if expected != nil {
		var st unix.Stat_t
		err := unix.Fstat(dirfd, &st)
		if err == nil && unixFileState(st) != *expected {
			err = fmt.Errorf("%w: %s", errProvisionChanged, vmDir)
		}
		if err != nil {
			unix.Close(dirfd)
			return -1, err
		}
	}
	return dirfd, nil
}

func unixFileState(st unix.Stat_t) ProvisionFileState {
	return ProvisionFileState{Exists: true, Volume: uint64(st.Dev), File: uint64(st.Ino)}
}

func verifyExclusiveUnixFile(st unix.Stat_t, path string, expected *ProvisionFileState) error {
	if expected != nil && unixFileState(st) != *expected {
		return fmt.Errorf("%w: %s", errProvisionChanged, path)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%w: %s is not a regular file", errProvisionUnsafeFile, path)
	}
	if uint64(st.Nlink) != 1 {
		return fmt.Errorf("%w: %s has %d hard links", errProvisionUnsafeFile, path, uint64(st.Nlink))
	}
	return nil
}

func verifyExclusiveUnixFD(fd int, path string, expected *ProvisionFileState) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return st, fmt.Errorf("inspect provisioning file %s: %w", path, err)
	}
	return st, verifyExclusiveUnixFile(st, path, expected)
}

func clearUnixReadOnlyIfExclusive(dirfd int, name, path string, expected ProvisionFileState) error {
	rofd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(rofd)
	if _, err := verifyExclusiveUnixFD(rofd, path, &expected); err != nil {
		return err
	}
	return unix.Fchmod(rofd, 0o600)
}

func writeProvisionMarkerAt(dirfd int, name string) error {
	fd, err := unix.Openat(dirfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if _, err := verifyExclusiveUnixFD(fd, name, nil); err != nil {
		return err
	}
	if err := unix.Ftruncate(fd, 0); err != nil {
		return err
	}
	_, err = unix.Write(fd, []byte("1\n"))
	return err
}

func secureRemoveProvisionImageOS(vmDir string, expected *provisionWipeState) error {
	var directory, image *ProvisionFileState
	if expected != nil {
		directory, image = &expected.directory, &expected.image
	}
	dirfd, err := openProvisionDirFD(vmDir, directory)
	if err != nil || dirfd < 0 {
		return err
	}
	defer unix.Close(dirfd)

	path := ProvisionImagePath(vmDir)
	var st unix.Stat_t
	err = unix.Fstatat(dirfd, ProvisionImageFilename, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		if image != nil && image.Exists {
			return fmt.Errorf("%w: %s", errProvisionChanged, path)
		}
		return finishUnixProvisionWipe(dirfd, path)
	}
	if err != nil {
		return err
	}
	if err := verifyExclusiveUnixFile(st, path, image); err != nil {
		return err
	}
	return takeAndWipeUnixProvisionImage(dirfd, vmDir, path, unixFileState(st))
}

func takeAndWipeUnixProvisionImage(dirfd int, vmDir, path string, identity ProvisionFileState) error {
	// A new publication uses the original name. Only the private directory
	// entry is used for the overwrite and unlink.
	stage := ".reims-go-provision-wipe-" + rand.Text()
	if err := unix.Mkdirat(dirfd, stage, 0o700); err != nil {
		return err
	}
	defer unix.Unlinkat(dirfd, stage, unix.AT_REMOVEDIR)
	stagedFD, err := unix.Openat(dirfd, stage, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(stagedFD)
	if err := unix.Renameat(dirfd, ProvisionImageFilename, stagedFD, ProvisionImageFilename); err != nil {
		return fmt.Errorf("take ownership of provisioning image: %w", err)
	}

	if wipeErr := wipeStagedUnixProvisionImage(stagedFD, path, identity); wipeErr != nil {
		// Link back only when the original name is still free. If it was
		// republished, leave the staged entry available for recovery.
		if err := unix.Linkat(stagedFD, ProvisionImageFilename, dirfd, ProvisionImageFilename, 0); err != nil {
			return errors.Join(wipeErr, fmt.Errorf("restore provisioning entry from %s: %w", filepath.Join(vmDir, stage), err))
		}
		if err := unix.Unlinkat(stagedFD, ProvisionImageFilename, 0); err != nil {
			return errors.Join(wipeErr, err)
		}
		if errors.Is(wipeErr, errProvisionChanged) || errors.Is(wipeErr, errProvisionUnsafeFile) {
			return wipeErr
		}
		var restored unix.Stat_t
		if err := unix.Fstatat(dirfd, ProvisionImageFilename, &restored, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return errors.Join(wipeErr, err)
		}
		if err := verifyExclusiveUnixFile(restored, path, &identity); err != nil {
			return errors.Join(wipeErr, err)
		}
		return errors.Join(wipeErr, clearUnixProvisionMarkers(dirfd, true))
	}
	return finishUnixProvisionWipe(dirfd, path)
}

func lockUnixProvisionState(dirfd int) (func(), error) {
	fd, err := unix.Openat(dirfd, provisionStateLockFilename, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := verifyExclusiveUnixFD(fd, provisionStateLockFilename, nil); err != nil {
		unix.Close(fd)
		return nil, err
	}
	for {
		err = unix.Flock(fd, unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
	}, nil
}

func withProvisionStateLock(vmDir string, fn func() error) error {
	dirfd, err := openProvisionDirFD(vmDir, nil)
	if err != nil {
		return err
	}
	if dirfd < 0 {
		return fmt.Errorf("VM directory %s does not exist", vmDir)
	}
	defer unix.Close(dirfd)
	unlock, err := lockUnixProvisionState(dirfd)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

func finishUnixProvisionWipe(dirfd int, path string) error {
	if beforeFinishProvisionWipe != nil {
		beforeFinishProvisionWipe()
	}
	unlock, err := lockUnixProvisionState(dirfd)
	if err != nil {
		return err
	}
	defer unlock()
	var published unix.Stat_t
	if err := unix.Fstatat(dirfd, ProvisionImageFilename, &published, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: %s was republished during secure wipe", errProvisionChanged, path)
	}
	return clearUnixProvisionMarkers(dirfd, false)
}

func wipeStagedUnixProvisionImage(dirfd int, path string, identity ProvisionFileState) error {
	openForWrite := func() (int, error) {
		return unix.Openat(dirfd, ProvisionImageFilename, unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	}
	fd, err := openForWrite()
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
		if err := clearUnixReadOnlyIfExclusive(dirfd, ProvisionImageFilename, path, identity); err != nil {
			return fmt.Errorf("make provisioning image writable: %w", err)
		}
		fd, err = openForWrite()
	}
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EMLINK) || errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENXIO) || errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("%w: %s: %w", errProvisionChanged, path, err)
		}
		return fmt.Errorf("open provisioning image for secure wipe: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := verifyExclusiveUnixFD(fd, path, &identity)
	if err != nil {
		f.Close()
		return err
	}
	if err := errors.Join(zeroFillFile(f, st.Size), f.Close()); err != nil {
		return err
	}
	return unix.Unlinkat(dirfd, ProvisionImageFilename, 0)
}

func clearUnixProvisionMarkers(dirfd int, pending bool) error {
	err := errors.Join(removeUnixProvisionMarkerAt(dirfd, provisionStagedMarkerFilename), removeUnixProvisionMarkerAt(dirfd, provisionReadyMarkerFilename))
	if pending {
		return errors.Join(err, writeProvisionMarkerAt(dirfd, provisionWipePendingFilename))
	}
	return errors.Join(err, removeUnixProvisionMarkerAt(dirfd, provisionWipePendingFilename))
}

func removeUnixProvisionMarkerAt(dirfd int, name string) error {
	err := unix.Unlinkat(dirfd, name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

func writeSafeProvisionMarker(vmDir, name string) error {
	dirfd, err := openProvisionDirFD(vmDir, nil)
	if err != nil || dirfd < 0 {
		return err
	}
	defer unix.Close(dirfd)
	return writeProvisionMarkerAt(dirfd, name)
}

func removeSafeProvisionMarker(vmDir, name string) error {
	dirfd, err := openProvisionDirFD(vmDir, nil)
	if err != nil || dirfd < 0 {
		return err
	}
	defer unix.Close(dirfd)
	return removeUnixProvisionMarkerAt(dirfd, name)
}
