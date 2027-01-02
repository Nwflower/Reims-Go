package coreipc

import "golang.org/x/sys/unix"

func socketCredentials(fd int) (int, int, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil || cred.Pid <= 0 {
		return 0, 0, ErrAuth
	}
	return int(cred.Pid), int(cred.Uid), nil
}
