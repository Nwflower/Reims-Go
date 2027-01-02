//go:build windows

package cli

import (
	"net"

	"github.com/Microsoft/go-winio"
)

func listenTestFyRunControl(endpoint string) (net.Listener, error) {
	return winio.ListenPipe(endpoint, nil)
}
