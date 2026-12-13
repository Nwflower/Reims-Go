package host

import (
	"fmt"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

const sioAFUnixGetPeerPID = 0x58000100 // afunix.h: _WSAIOR(IOC_VENDOR, 256)

// UnixPeerPID 通过 Windows SIO_AF_UNIX_GETPEERPID 单次系统调用查询 AF_UNIX 对端 PID。
func UnixPeerPID(conn *net.UnixConn) (uint32, error) {
	rc, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid uint64
	var returned uint32
	var ioctlErr error
	if err := rc.Control(func(fd uintptr) {
		ioctlErr = windows.WSAIoctl(
			windows.Handle(fd),
			sioAFUnixGetPeerPID,
			nil,
			0,
			(*byte)(unsafe.Pointer(&pid)),
			uint32(unsafe.Sizeof(pid)),
			&returned,
			nil,
			0,
		)
	}); err != nil {
		return 0, err
	}
	if ioctlErr != nil {
		return 0, ioctlErr
	}
	if pid == 0 || pid > uint64(^uint32(0)) {
		return 0, fmt.Errorf("invalid AF_UNIX peer pid %d", pid)
	}
	return uint32(pid), nil
}
