package corectl

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configBase() (string, error) { return os.UserCacheDir() } // LocalAppData, never roaming

func privateDir(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

func mutexIdentity(dir string) (*uint16, string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, "", err
	}
	sid := user.User.Sid.String()
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(absolute)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	// Resolve junctions, symlinks and short names through the actual directory.
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return nil, "", err
	}
	if n == 0 || int(n) >= len(buf) {
		return nil, "", errors.New("invalid Core directory path")
	}
	path := strings.ToLower(windows.UTF16ToString(buf[:n]))
	key := sha256.Sum256([]byte(sid + "\x00" + path))
	return windows.StringToUTF16Ptr(fmt.Sprintf(`Global\Reims-Go-Core-%x`, key)), sid, nil
}

// Exclusive creation, not thread ownership: the last handle disappears on
// process death. Do not retain the handle returned with ERROR_ALREADY_EXISTS.
func takeLock(dir string) (func(), error) {
	name, sid, err := mutexIdentity(dir)
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + sid + ")")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateMutex(&sa, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return nil, ErrAlreadyRunning
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

func lockHeld(dir string) (bool, error) {
	name, _, err := mutexIdentity(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	windows.CloseHandle(h)
	return true, nil
}
