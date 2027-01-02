//go:build !windows

package fyrun

import (
	"context"
	"net"
)

func dialControl(ctx context.Context, endpoint string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", endpoint)
}
