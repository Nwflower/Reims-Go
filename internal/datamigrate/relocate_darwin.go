package datamigrate

import (
	"bytes"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func readMigrationMetadata(root *os.Root, file *migrationFile) error {
	// O_SYMLINK opens the link itself, including when it has its own xattrs.
	f, err := root.OpenFile(file.name, os.O_RDONLY|unix.O_SYMLINK|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fd := int(f.Fd())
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
		return fmt.Errorf("use a metadata-preserving copy for %s: file has an access control list", file.name)
	}
	file.xattrs = nil
	size, err := unix.Flistxattr(fd, nil)
	if err == unix.ENOTSUP || (err == nil && size == 0) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "list extended attributes", Path: f.Name(), Err: err}
	}
	names := make([]byte, size)
	n, err := unix.Flistxattr(fd, names)
	if err != nil {
		return &os.PathError{Op: "list extended attributes", Path: f.Name(), Err: err}
	}
	file.xattrs = make(map[string]string)
	for name := range bytes.SplitSeq(names[:n], []byte{0}) {
		if len(name) == 0 {
			continue
		}
		// Resource forks can be as large as a disk image.
		if string(name) == "com.apple.ResourceFork" {
			return fmt.Errorf("use a metadata-preserving copy for %s: file has a resource fork", file.name)
		}
		value, err := migrationXattr(f, string(name))
		if err != nil {
			return err
		}
		file.xattrs[string(name)] = value
	}
	return nil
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
	if len(file.xattrs) == 0 {
		return nil
	}
	// Darwin authorizes directory and symlink xattr writes on the vnode.
	// O_SYMLINK keeps a link's attributes separate from its target's.
	f, err := root.OpenFile(file.name, os.O_RDONLY|unix.O_SYMLINK|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return syncFileXattrs(f, file.xattrs, write)
}

func syncFileXattrs(f *os.File, xattrs map[string]string, write bool) error {
	for name, want := range xattrs {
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
