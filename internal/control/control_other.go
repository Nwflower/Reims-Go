//go:build !windows && !unix

package control

import (
	"context"
	"errors"
	"net"
)

type Server struct{}

func currentUserScope() string { return "unsupported" }

func ListenWithOptions(string, Handler, Options) (*Server, error) {
	return nil, errors.ErrUnsupported
}

func Dial(context.Context) (net.Conn, error) {
	return nil, errors.ErrUnsupported
}

func (*Server) SetGeneration(uint64) {}

func (*Server) SessionGeneration(string) (uint64, bool) { return 0, false }

func (*Server) Drain(context.Context) error { return nil }

func (*Server) Close() error { return nil }
