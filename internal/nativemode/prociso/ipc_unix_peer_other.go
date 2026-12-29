//go:build !windows && !linux

package prociso

import (
	"fmt"
	"net"
)

func unixPeerIdentity(net.Conn) (PeerIdentity, error) {
	return PeerIdentity{}, fmt.Errorf("peer credential verification is unsupported on this platform")
}
