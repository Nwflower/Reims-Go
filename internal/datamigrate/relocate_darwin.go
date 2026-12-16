package datamigrate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openMetadata(root *os.Root, name string) (*os.File, error) {
	// Root.OpenFile adds O_NOFOLLOW and may resolve a symlink on ELOOP.
	// Pin the parent with Root, then open only the basename with O_SYMLINK
	// so link attributes cannot be read from (or written to) its target.
	base := filepath.Base(name)
	if !filepath.IsLocal(name) || base == "." || base == ".." {
		return nil, os.ErrInvalid
	}
	dir, err := root.OpenFile(filepath.Dir(name), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), base, unix.O_RDONLY|unix.O_SYMLINK|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open metadata", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), filepath.Join(dir.Name(), base)), nil
}

func readMigrationMetadata(root *os.Root, file *migrationFile) error {
	f, err := openMetadata(root, file.name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !sameMigrationInfo(file.info, info) {
		return fmt.Errorf("source changed while reading metadata: %s", file.name)
	}
	// Don't silently turn a protected, compressed or cloud-only file into
	// an ordinary writable (and potentially much larger) local copy.
	const unsupported = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.UF_COMPRESSED |
		unix.SF_IMMUTABLE | unix.SF_APPEND | unix.SF_NOUNLINK | unix.SF_RESTRICTED | unix.SF_DATALESS
	if flags := info.Sys().(*syscall.Stat_t).Flags & unsupported; flags != 0 {
		return fmt.Errorf("use a metadata-preserving copy for %s: unsupported file flags %#x", file.name, flags)
	}
	if err := checkMigrationACL(f); err != nil {
		return err
	}
	file.xattrs, err = snapshotXattrs(f)
	return err
}

func checkMigrationACL(f *os.File) error {
	attr := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_EXTENDED_SECURITY}
	// XNU returns the length followed by five attribute groups. The security
	// bit is set only when an ACL is present; its variable payload is unused.
	var result struct {
		size      uint32
		groups    [unix.ATTR_BIT_MAP_COUNT]uint32
		reference [2]uint32
	}
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, f.Fd(), uintptr(unsafe.Pointer(&attr)), uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), 0, 0)
	if errno != 0 {
		return &os.PathError{Op: "inspect access control list", Path: f.Name(), Err: errno}
	}
	if result.groups[0]&unix.ATTR_CMN_EXTENDED_SECURITY != 0 {
		return fmt.Errorf("use a metadata-preserving copy for %s: file has an access control list", f.Name())
	}
	return nil
}

func snapshotXattrs(f *os.File) (map[string]string, error) {
	fd := int(f.Fd())
	size, err := unix.Flistxattr(fd, nil)
	if err == unix.ENOTSUP || (err == nil && size == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, &os.PathError{Op: "list extended attributes", Path: f.Name(), Err: err}
	}
	names := make([]byte, size)
	n, err := unix.Flistxattr(fd, names)
	if err != nil {
		return nil, &os.PathError{Op: "list extended attributes", Path: f.Name(), Err: err}
	}
	attrs := make(map[string]string)
	for name := range bytes.SplitSeq(names[:n], []byte{0}) {
		if len(name) == 0 {
			continue
		}
		// Resource forks can be as large as a disk image.
		if string(name) == "com.apple.ResourceFork" {
			return nil, fmt.Errorf("use a metadata-preserving copy for %s: file has a resource fork", f.Name())
		}
		value, err := migrationXattr(f, string(name))
		if err != nil {
			return nil, err
		}
		attrs[string(name)] = value
	}
	return attrs, nil
}

func migrationXattr(f *os.File, name string) (string, error) {
	fd := int(f.Fd())
	size, err := unix.Fgetxattr(fd, name, nil)
	if err != nil {
		return "", &os.PathError{Op: "read " + name, Path: f.Name(), Err: err}
	}
	value := make([]byte, size)
	n, err := unix.Fgetxattr(fd, name, value)
	if err != nil {
		return "", &os.PathError{Op: "read " + name, Path: f.Name(), Err: err}
	}
	if n != size {
		return "", fmt.Errorf("extended attribute %s changed: %s", name, f.Name())
	}
	return string(value), nil
}

func syncMigrationXattrs(root *os.Root, file migrationFile, write bool) error {
	f, err := openMetadata(root, file.name)
	if err != nil {
		return err
	}
	defer f.Close()
	// A target may inherit an ACL even if the original had no attributes.
	if err := checkMigrationACL(f); err != nil {
		return err
	}
	return syncFileXattrs(f, file.xattrs, write)
}

func syncFileXattrs(f *os.File, xattrs map[string]string, write bool) error {
	for name, want := range xattrs {
		// macOS stamps provenance on creation and may reject or silently
		// discard writes. Keep it in the source snapshot for change detection,
		// but leave the new vnode's own provenance intact. Quarantine and all
		// other copied attributes must round-trip byte for byte.
		if name == "com.apple.provenance" {
			continue
		}
		if write {
			if err := unix.Fsetxattr(int(f.Fd()), name, []byte(want), 0); err != nil {
				return &os.PathError{Op: "write " + name, Path: f.Name(), Err: err}
			}
		}
		value, err := migrationXattr(f, name)
		if err != nil {
			return err
		}
		if value != want {
			return fmt.Errorf("extended attribute %s differs: %s", name, f.Name())
		}
	}
	return nil
}

func checkMigrationDestination(stage *os.Root, files []migrationFile) error {
	dir, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := checkMigrationACL(dir); err != nil {
		return err
	}
	for _, file := range files {
		if !file.info.Mode().IsRegular() || !hasHoles(file.info) {
			continue
		}
		return probeSparseVolume(stage)
	}
	return nil
}

// Check the actual target volume before streaming a large sparse VM.
func probeSparseVolume(stage *os.Root) (err error) {
	const name = ".sparse-test"
	f, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close(), stage.Remove(name)) }()
	const gap = 1 << 20
	if _, err = f.WriteAt([]byte{1}, gap); err != nil {
		return err
	}
	if err := releaseDarwinHole(f, 0, gap); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !hasHoles(info) {
		return ErrSparseUnsupported
	}
	return nil
}

func hasHoles(info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Blocks*512 < info.Size()
}

func migrationWriter(file *os.File, source os.FileInfo) io.WriteCloser {
	w := &sparseWriter{file: file}
	if hasHoles(source) {
		w.release = releaseDarwinHole
	}
	return w
}

// APFS can physically allocate short gaps on a write past EOF, even when
// the file was truncated to its final size first. Release full zero pages
// only after writing the following extent, or truncating at the final hole.
func releaseDarwinHole(file *os.File, start, length int64) error {
	const page = int64(len(zeroBlock))
	end := (start + length) / page * page
	start = (start + page - 1) / page * page
	if end <= start {
		return nil
	}
	// Darwin fpunchhole_t from <sys/fcntl.h>.
	hole := struct {
		flags, reserved uint32
		offset, length  int64
	}{offset: start, length: end - start}
	_, _, errno := unix.Syscall(unix.SYS_FCNTL, file.Fd(), unix.F_PUNCHHOLE, uintptr(unsafe.Pointer(&hole)))
	if errno != 0 {
		err := &os.PathError{Op: "release sparse extent", Path: file.Name(), Err: errno}
		if errno == unix.ENOTSUP || errno == unix.EOPNOTSUPP || errno == unix.EINVAL || errno == unix.ENOTTY {
			return fmt.Errorf("%w: %w", ErrSparseUnsupported, err)
		}
		return err
	}
	return nil
}
