//go:build !windows

package installer

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const unixWipeStagingPrefix = ".reims-go-provision-wiping-"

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
	return unixWipeStagingPrefix + hex.EncodeToString(b[:])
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

	// Best-effort write the wipe-pending marker before renaming; even if the
	// marker cannot be written (e.g. disk full or occupied path), the staged
	// ".reims-go-provision-wiping-*" file itself is detected by
	// HasProvisionWipePending so cold start always resumes wiping it.
	_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)

	// Atomically move the provisioning image to a unique private sibling name
	// before wiping so cleanup can never unlink a replacement image published
	// concurrently under the original name. If wiping fails, leave the entry
	// staged (never Renameat back over the original name) so cold-start
	// recovery finishes wiping it without risking overwriting a newer image.
	staged := uniqueWipeStagingName()
	if err := unix.Renameat(dirFD, name, dirFD, staged); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, "", os.ErrNotExist
		}
		return nil, nil, "", err
	}

	f, st, err := openStagedRegularNoFollow(dirFD, vmDir, staged)
	if err != nil {
		if errors.Is(err, errProvisionSymlink) {
			if uerr := unix.Unlinkat(dirFD, staged, 0); uerr != nil && !errors.Is(uerr, unix.ENOENT) {
				return nil, nil, "", uerr
			}
			// Staged symlink was already unlinked; never touch whatever may
			// now occupy the original filename.
			return nil, nil, "", errProvisionStagedHandled
		}
		return nil, nil, "", err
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
	dirFile, err := openDirFD(root)
	if err != nil {
		return false
	}
	defer func() { _ = dirFile.Close() }()
	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, unixWipeStagingPrefix) {
			continue
		}
		if st, err := root.Lstat(name); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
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
		if !strings.HasPrefix(name, unixWipeStagingPrefix) {
			continue
		}
		// Pre-check entry type without following links so a mode-000 non-regular
		// entry (e.g. unreadable FIFO) does not fail with EACCES on open and
		// wedge cleanup; openStagedRegularNoFollow still enforces handle checks.
		linfo, lerr := root.Lstat(name)
		if errors.Is(lerr, os.ErrNotExist) {
			continue
		}
		if lerr == nil {
			if linfo.Mode()&os.ModeSymlink != 0 {
				if uerr := unix.Unlinkat(dirFD, name, 0); uerr != nil && !errors.Is(uerr, unix.ENOENT) {
					errs = append(errs, uerr)
				}
				continue
			}
			if !linfo.Mode().IsRegular() {
				continue
			}
		}
		f, st, oerr := openStagedRegularNoFollow(dirFD, vmDir, name)
		if errors.Is(oerr, os.ErrNotExist) {
			continue
		}
		if errors.Is(oerr, errProvisionSymlink) {
			if uerr := unix.Unlinkat(dirFD, name, 0); uerr != nil && !errors.Is(uerr, unix.ENOENT) {
				errs = append(errs, uerr)
			}
			continue
		}
		if errors.Is(oerr, errProvisionNotRegular) {
			// Not a regular credential image (e.g. directory/FIFO); skip so it
			// cannot permanently wedge finish_install or VM deletion.
			continue
		}
		if oerr != nil {
			errs = append(errs, fmt.Errorf("open leftover staged provisioning image %s: %w", name, oerr))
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
	// Leave the staged file in place rather than renaming back over the
	// original filename; HasProvisionWipePending and wipeStaleStagedProvisionFiles
	// will finish wiping it on retry without risking overwriting a newer image.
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
