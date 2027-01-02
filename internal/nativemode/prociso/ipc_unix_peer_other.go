//go:build !windows && !linux && !darwin

package prociso

import "fmt"

func unixPeerCred(int) (uint32, uint32, error) {
	return 0, 0, fmt.Errorf("peer credential verification is unsupported on this platform")
}
