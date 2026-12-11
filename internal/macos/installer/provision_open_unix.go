//go:build !windows

package installer

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	unixWipeStagingPrefix       = ".reims-go-provision-wiping-"
	unixWipeStagingRecordSuffix = ".record"
	unixWipeStagingRecordMagic  = "reims-go-provision-wipe-v1"
)

func openDirFD(root *os.Root) (*os.File, error) {
	return root.Open(".")
}

func lockProvisionRoot(root *os.Root) (func(), error) {
	dirFile, err := openDirFD(root)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := unix.Flock(int(dirFile.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = dirFile.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			_ = dirFile.Close()
			return nil, fmt.Errorf("timeout acquiring provisioning directory lock: %w", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	return func() {
		_ = unix.Flock(int(dirFile.Fd()), unix.LOCK_UN)
		_ = dirFile.Close()
	}, nil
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
	return unixWipeStagingPrefix + hex.EncodeToString(b[:])
}

func isUnixWipeStagingName(name string) bool {
	if !strings.HasPrefix(name, unixWipeStagingPrefix) {
		return false
	}
	hexPart := strings.TrimPrefix(name, unixWipeStagingPrefix)
	if len(hexPart) != 16 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func formatUnixWipeRecord(staged string, dev, ino uint64) string {
	return fmt.Sprintf("%s\n%s\n%d:%d\n", unixWipeStagingRecordMagic, staged, dev, ino)
}

func writeUnixWipeRecord(dirFD int, vmDir, staged string, dev, ino uint64, exclusive bool) error {
	recordName := staged + unixWipeStagingRecordSuffix
	flags := unix.O_CREAT | unix.O_WRONLY
	if exclusive {
		flags |= unix.O_EXCL
	}
	f, err := openAtNoFollow(dirFD, vmDir, recordName, flags, 0o600)
	if err != nil {
		return err
	}
	st, serr := f.Stat()
	if serr != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		if serr != nil {
			return serr
		}
		return errProvisionNotRegular
	}
	if !exclusive {
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return err
		}
	}
	if _, err := f.WriteString(formatUnixWipeRecord(staged, dev, ino)); err != nil {
		_ = f.Close()
		if exclusive {
			_ = unix.Unlinkat(dirFD, recordName, 0)
		}
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		if exclusive {
			_ = unix.Unlinkat(dirFD, recordName, 0)
		}
		return err
	}
	return f.Close()
}

func readUnixWipeRecord(dirFD int, vmDir, staged string) (dev, ino uint64, ok bool) {
	if !isUnixWipeStagingName(staged) {
		return 0, 0, false
	}
	f, err := openAtNoFollow(dirFD, vmDir, staged+unixWipeStagingRecordSuffix, unix.O_RDONLY, 0)
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	st, serr := f.Stat()
	if serr != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 512 {
		return 0, 0, false
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, 513))
	if rerr != nil {
		return 0, 0, false
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 || lines[0] != unixWipeStagingRecordMagic || lines[1] != staged {
		return 0, 0, false
	}
	devStr, inoStr, hasSep := strings.Cut(lines[2], ":")
	if !hasSep {
		return 0, 0, false
	}
	d, err1 := strconv.ParseUint(devStr, 10, 64)
	i, err2 := strconv.ParseUint(inoStr, 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return d, i, true
}

func openStagedRegularNoFollow(dirFD int, vmDir, staged string) (*os.File, os.FileInfo, error) {
	f, err := openAtNoFollow(dirFD, vmDir, staged, unix.O_WRONLY, 0)
	if errors.Is(err, unix.EACCES) || errors.Is(err, os.ErrPermission) {
		rf, rerr := openAtNoFollow(dirFD, vmDir, staged, unix.O_RDONLY, 0)
		if errors.Is(rerr, errProvisionSymlink) || errors.Is(rerr, errProvisionNotRegular) {
			return nil, nil, rerr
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

func openProvisionRegularForWipe(root *os.Root, vmDir, name string) (*os.File, os.FileInfo, string, error) {
	dirFile, err := openDirFD(root)
	if err != nil {
		return nil, nil, "", err
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())

	var lstat unix.Stat_t
	if err := unix.Fstatat(dirFD, name, &lstat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, "", os.ErrNotExist
		}
		return nil, nil, "", err
	}
	mode := lstat.Mode & unix.S_IFMT
	isSymlink := mode == unix.S_IFLNK
	if !isSymlink && mode != unix.S_IFREG {
		return nil, nil, "", errProvisionNotRegular
	}

	if !isSymlink {
		_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
	}

	// Atomically bind a staging record to the staged filename and file identity
	// before renaming so crash recovery only wipes files created by Reims.
	var staged string
	var recErr error
	for attempt := 0; attempt < 8; attempt++ {
		staged = uniqueWipeStagingName()
		recErr = writeUnixWipeRecord(dirFD, vmDir, staged, uint64(lstat.Dev), uint64(lstat.Ino), true)
		if recErr == nil {
			break
		}
		if !errors.Is(recErr, unix.EEXIST) && !errors.Is(recErr, os.ErrExist) {
			return nil, nil, "", recErr
		}
	}
	if recErr != nil {
		return nil, nil, "", recErr
	}
	recordName := staged + unixWipeStagingRecordSuffix

	if err := unix.Renameat(dirFD, name, dirFD, staged); err != nil {
		_ = unix.Unlinkat(dirFD, recordName, 0)
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, "", os.ErrNotExist
		}
		return nil, nil, "", err
	}

	f, st, err := openStagedRegularNoFollow(dirFD, vmDir, staged)
	if err != nil {
		if errors.Is(err, errProvisionSymlink) {
			uerr := unix.Unlinkat(dirFD, staged, 0)
			_ = unix.Unlinkat(dirFD, recordName, 0)
			if uerr != nil && !errors.Is(uerr, unix.ENOENT) {
				return nil, nil, "", uerr
			}
			return nil, nil, "", errProvisionStagedHandled
		}
		if errors.Is(err, errProvisionNotRegular) {
			_ = unix.Unlinkat(dirFD, recordName, 0)
		}
		return nil, nil, "", err
	}
	var fstat unix.Stat_t
	if ferr := unix.Fstat(int(f.Fd()), &fstat); ferr == nil {
		if uint64(fstat.Dev) != uint64(lstat.Dev) || uint64(fstat.Ino) != uint64(lstat.Ino) {
			_ = writeUnixWipeRecord(dirFD, vmDir, staged, uint64(fstat.Dev), uint64(fstat.Ino), false)
		}
	}
	return f, st, staged, nil
}

func hasStaleStagedProvisionFiles(vmDir string) bool {
	if strings.TrimSpace(vmDir) == "" {
		return false
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return hasStaleStagedProvisionFilesInRoot(root, vmDir)
}

func hasStaleStagedProvisionFilesInRoot(root *os.Root, vmDir string) bool {
	if root == nil {
		return false
	}
	dirFile, err := openDirFD(root)
	if err != nil {
		return false
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())
	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		recDev, recIno, ok := readUnixWipeRecord(dirFD, vmDir, name)
		if !ok {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue
		}
		if st.Mode&unix.S_IFMT == unix.S_IFREG && uint64(st.Dev) == recDev && uint64(st.Ino) == recIno {
			return true
		}
	}
	return false
}

// checkUnverifiedStagedProvisionFilesInRoot fails if any entry has a recognized
// Reims staging record while the staged file itself cannot be verified against
// the recorded (dev, ino) (for example after a file-level backup restore).
func checkUnverifiedStagedProvisionFilesInRoot(root *os.Root, vmDir string) error {
	if root == nil {
		return nil
	}
	dirFile, err := openDirFD(root)
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())
	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		recDev, recIno, ok := readUnixWipeRecord(dirFD, vmDir, name)
		if !ok {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return fmt.Errorf("inspect staged provisioning file %s: %w", name, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || uint64(st.Dev) != recDev || uint64(st.Ino) != recIno {
			return fmt.Errorf("staged provisioning file %s does not match its staging record identity; refusing to skip or relocate unwiped media", name)
		}
	}
	return nil
}

func wipeStaleStagedProvisionFiles(root *os.Root, vmDir string) error {
	dirFile, err := openDirFD(root)
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()
	dirFD := int(dirFile.Fd())

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, unixWipeStagingRecordSuffix) {
			staged := strings.TrimSuffix(name, unixWipeStagingRecordSuffix)
			if _, _, ok := readUnixWipeRecord(dirFD, vmDir, staged); ok {
				var st unix.Stat_t
				if ferr := unix.Fstatat(dirFD, staged, &st, unix.AT_SYMLINK_NOFOLLOW); errors.Is(ferr, unix.ENOENT) {
					_ = unix.Unlinkat(dirFD, name, 0)
				}
			}
			continue
		}
		recDev, recIno, ok := readUnixWipeRecord(dirFD, vmDir, name)
		if !ok {
			continue
		}
		var lstat unix.Stat_t
		if lerr := unix.Fstatat(dirFD, name, &lstat, unix.AT_SYMLINK_NOFOLLOW); lerr != nil {
			if errors.Is(lerr, unix.ENOENT) {
				_ = unix.Unlinkat(dirFD, name+unixWipeStagingRecordSuffix, 0)
			}
			continue
		}
		if lstat.Mode&unix.S_IFMT != unix.S_IFREG || uint64(lstat.Dev) != recDev || uint64(lstat.Ino) != recIno {
			continue
		}
		f, st, oerr := openStagedRegularNoFollow(dirFD, vmDir, name)
		if errors.Is(oerr, os.ErrNotExist) {
			_ = unix.Unlinkat(dirFD, name+unixWipeStagingRecordSuffix, 0)
			continue
		}
		if errors.Is(oerr, errProvisionSymlink) || errors.Is(oerr, errProvisionNotRegular) {
			continue
		}
		if oerr != nil {
			errs = append(errs, fmt.Errorf("open leftover staged provisioning image %s: %w", name, oerr))
			continue
		}
		var fstat unix.Stat_t
		if ferr := unix.Fstat(int(f.Fd()), &fstat); ferr != nil || uint64(fstat.Dev) != recDev || uint64(fstat.Ino) != recIno {
			_ = f.Close()
			continue
		}
		werr := overwriteFileZeros(f, st.Size())
		if werr != nil {
			_ = f.Close()
			errs = append(errs, werr)
			continue
		}
		if rerr := removeWipedProvisionFile(root, f, st, name); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			errs = append(errs, rerr)
		}
	}
	return errors.Join(errs...)
}

func abortWipeProvisionFile(_ *os.Root, f *os.File, _, _ string) {
	// Leave the staged file and its record in place rather than renaming back
	// over the original filename; HasProvisionWipePending and
	// wipeStaleStagedProvisionFiles will finish wiping it on retry.
	if f != nil {
		_ = f.Close()
	}
}

func removeWipedProvisionFile(root *os.Root, f *os.File, _ os.FileInfo, stagedName string) error {
	dirFile, err := openDirFD(root)
	if err != nil {
		_ = f.Close()
		return err
	}
	defer func() { _ = dirFile.Close() }()

	dirFD := int(dirFile.Fd())
	unlinkErr := unix.Unlinkat(dirFD, stagedName, 0)
	if unlinkErr == nil || errors.Is(unlinkErr, unix.ENOENT) {
		_ = unix.Unlinkat(dirFD, stagedName+unixWipeStagingRecordSuffix, 0)
	}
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
