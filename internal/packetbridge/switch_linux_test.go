package packetbridge

import (
	"context"
	"net"
	"path/filepath"
)

func testSwitchEndpoint(dir string) string { return filepath.Join(dir, "switch.sock") }

func dialTestSwitch(ctx context.Context, name string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", name)
}
