//go:build !windows

package cli

import "net"

func listenTestFyRunControl(endpoint string) (net.Listener, error) {
	return net.Listen("unix", endpoint)
}
