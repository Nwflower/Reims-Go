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

// ResolveProvisionDirectory returns the filesystem path of the VM directory target.
func ResolveProvisionDirectory(vmDir string) (string, error) {
	return filepath.EvalSymlinks(vmDir)
}

func openProvisionDirFD(vmDir string, expected *ProvisionFileState) (int, error) {
	resolved, err := ResolveProvisionDirectory(vmDir)
	var dirfd int
	if err == nil {
		dirfd, err = unix.Open(resolved, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}
	if errors.Is(err, os.ErrNotExist) {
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

func provisionFileSize(vmDir, name string) int64 {
	dirfd, err := openProvisionDirFD(vmDir, nil)
	if err != nil || dirfd < 0 {
		return -1
	}
	defer unix.Close(dirfd)
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1
	}
	defer unix.Close(fd)
	st, err := verifyExclusiveUnixFD(fd, name, nil)
	if err != nil {
		return -1
	}
	return st.Size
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

func secureRemoveProvisionImageOS(vmDir string, expected *provisionWipeState) (bool, error) {
	var directory, image *ProvisionFileState
	if expected != nil {
		directory, image = &expected.directory, &expected.image
	}
	dirfd, err := openProvisionDirFD(vmDir, directory)
	if err != nil || dirfd < 0 {
		return false, err
	}
	defer unix.Close(dirfd)

	path := ProvisionImagePath(vmDir)
	var st unix.Stat_t
	err = unix.Fstatat(dirfd, ProvisionImageFilename, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		if image != nil && image.Exists {
			return false, fmt.Errorf("%w: %s", errProvisionChanged, path)
		}
		return finishUnixProvisionWipe(dirfd, path)
	}
	if err != nil {
		return false, err
	}
	if err := verifyExclusiveUnixFile(st, path, image); err != nil {
		return false, err
	}
	err = takeAndWipeUnixProvisionImage(dirfd, vmDir, path, unixFileState(st))
	return err == nil, err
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
		return restoreStagedUnixProvisionImage(dirfd, stagedFD, ProvisionImagePath(filepath.Join(vmDir, stage)), path, identity, wipeErr)
	}
	_, err = finishUnixProvisionWipe(dirfd, path)
	return err
}

func restoreStagedUnixProvisionImage(dirfd, stagedFD int, stagedPath, path string, identity ProvisionFileState, wipeErr error) error {
	if err := unix.Linkat(stagedFD, ProvisionImageFilename, dirfd, ProvisionImageFilename, 0); err != nil {
		restoreErr := fmt.Errorf("restore provisioning entry from %s: %w", stagedPath, err)
		overwriteErr := overwriteStagedUnixProvisionImage(stagedFD, stagedPath, identity)
		if err := unix.Unlinkat(stagedFD, ProvisionImageFilename, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return errors.Join(wipeErr, restoreErr, overwriteErr, fmt.Errorf("remove private provisioning image %s: %w", stagedPath, err))
		}
		return errors.Join(wipeErr, restoreErr, overwriteErr)
	}
	if err := unix.Unlinkat(stagedFD, ProvisionImageFilename, 0); err != nil {
		return errors.Join(wipeErr, fmt.Errorf("remove private provisioning image %s: %w", stagedPath, err))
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
	_, err := clearUnixProvisionMarkers(dirfd, true)
	return errors.Join(wipeErr, err)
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

func finishUnixProvisionWipe(dirfd int, path string) (bool, error) {
	if beforeFinishProvisionWipe != nil {
		beforeFinishProvisionWipe()
	}
	unlock, err := lockUnixProvisionState(dirfd)
	if err != nil {
		return false, err
	}
	defer unlock()
	var published unix.Stat_t
	if err := unix.Fstatat(dirfd, ProvisionImageFilename, &published, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("%w: %s was republished during secure wipe", errProvisionChanged, path)
	}
	return clearUnixProvisionMarkers(dirfd, false)
}

func wipeStagedUnixProvisionImage(dirfd int, path string, identity ProvisionFileState) error {
	if err := overwriteStagedUnixProvisionImage(dirfd, path, identity); err != nil {
		return err
	}
	return unix.Unlinkat(dirfd, ProvisionImageFilename, 0)
}

func overwriteStagedUnixProvisionImage(dirfd int, path string, identity ProvisionFileState) error {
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
	return errors.Join(zeroFillFile(f, st.Size), f.Close())
}

func clearUnixProvisionMarkers(dirfd int, pending bool) (bool, error) {
	staged, stagedErr := removeUnixProvisionMarkerAt(dirfd, provisionStagedMarkerFilename)
	ready, readyErr := removeUnixProvisionMarkerAt(dirfd, provisionReadyMarkerFilename)
	if pending {
		return staged || ready, errors.Join(stagedErr, readyErr, writeProvisionMarkerAt(dirfd, provisionWipePendingFilename))
	}
	wipe, wipeErr := removeUnixProvisionMarkerAt(dirfd, provisionWipePendingFilename)
	return staged || ready || wipe, errors.Join(stagedErr, readyErr, wipeErr)
}

func removeUnixProvisionMarkerAt(dirfd int, name string) (bool, error) {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	if _, err := verifyExclusiveUnixFD(fd, name, nil); err != nil {
		return false, err
	}
	err = unix.Unlinkat(dirfd, name, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	return err == nil, err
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
	_, err = removeUnixProvisionMarkerAt(dirfd, name)
	return err
}
