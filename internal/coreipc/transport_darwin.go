package coreipc

import "golang.org/x/sys/unix"

func socketCredentials(fd int) (int, int, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, 0, err
	}
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil || pid <= 0 {
		return 0, 0, ErrAuth
	}
	return pid, int(cred.Uid), nil
}
