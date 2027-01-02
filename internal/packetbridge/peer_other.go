//go:build !windows && !linux

package packetbridge

import (
	"context"
	"net"
)

func verifyUnixPeer(context.Context, *net.UnixConn, Config) error { return Available() }

func authorizePeer(context.Context, net.Conn, Config) error { return Available() }
