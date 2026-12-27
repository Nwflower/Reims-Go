//go:build windows

package privsock

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	sioAFUnixGetPeerPID = 0x58000100
	reparseTagAFUnix    = 0x80000023
)

func refused(err error) bool { return errors.Is(err, windows.WSAECONNREFUSED) }

func peerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid, returned uint32
	var ioErr error
	if err := raw.Control(func(fd uintptr) {
		ioErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &returned, nil, 0)
	}); err != nil {
		return 0, err
	}
	return int(pid), ioErr
}

// openEntry opens the directory entry itself, never the target of a link.
func openEntry(path string, access uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// ownedByUser accepts the current user and, because an elevated process
// creates objects owned by the Administrators group, that group too.
func ownedByUser(h windows.Handle) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if owner.Equals(user.User.Sid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return nil
	}
	return fmt.Errorf("%w: owned by %s", ErrUnmanaged, owner)
}

func checkOwner(paths ...string) error {
	for _, path := range paths {
		h, err := openEntry(path, windows.READ_CONTROL)
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}
		err = ownedByUser(h)
		_ = windows.CloseHandle(h)
		if err != nil {
			return fmt.Errorf("check owner of %s: %w", path, err)
		}
	}
	return nil
}

// removeSocket deletes through one handle, so the object that passed the type
// check is the object that is deleted.
func removeSocket(path string) error {
	h, err := openEntry(path, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open socket %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	var tag struct{ attributes, reparseTag uint32 }
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo,
		(*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
		return fmt.Errorf("inspect socket %s: %w", path, err)
	}
	if tag.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || tag.reparseTag != reparseTagAFUnix {
		return fmt.Errorf("%w: %s is not a socket", ErrUnmanaged, path)
	}
	remove := byte(1)
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1); err != nil {
		return fmt.Errorf("remove socket %s: %w", path, err)
	}
	return nil
}
