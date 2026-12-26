//go:build !windows && !unix

package cli

import (
	"context"
	"errors"
	"net"
)

func dialPluginControl(context.Context, string) (net.Conn, error) {
	return nil, errors.New("plugin connect is available on desktop builds with local control")
}
