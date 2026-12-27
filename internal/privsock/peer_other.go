//go:build unix && !linux && !darwin

package privsock

import "errors"

func socketPeerPID(int) (int, error) {
	return 0, errors.New("this platform cannot identify a socket listener")
}
