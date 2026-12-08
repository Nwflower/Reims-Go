package datamigrate

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

func checkMigrationMetadata(root *os.Root, file migrationFile) error {
	path := filepath.Join(root.Name(), file.name)
	size, err := unix.Llistxattr(path, nil)
	if err != nil && err != unix.ENOTSUP {
		return &os.PathError{Op: "list extended attributes", Path: path, Err: err}
	}
	if size > 0 {
		return fmt.Errorf("use a metadata-preserving copy for %s: file has extended attributes", file.name)
	}
	// Darwin keeps ACLs outside listxattr. getattrlist returns an attribute
	// reference with zero length for a file without an extended security ACL.
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	attr := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	var result struct{ size, offset, length uint32 }
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attr)), uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), unix.FSOPT_NOFOLLOW, 0)
	if errno != 0 {
		return &os.PathError{Op: "inspect access control list", Path: path, Err: errno}
	}
	if result.length != 0 {
		return fmt.Errorf("use a metadata-preserving copy for %s: file has an access control list", file.name)
	}
	return nil
}
