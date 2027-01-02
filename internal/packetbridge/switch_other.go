//go:build !windows

package packetbridge

import (
	"net"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/privsock"
)

func switchAddress(endpoint string) (string, error) {
	if runtime.GOOS != "linux" {
		return "", Available()
	}
	if !filepath.IsAbs(endpoint) || len(endpoint) >= 108 || strings.ContainsAny(endpoint, ":\x00") ||
		strings.HasSuffix(endpoint, "/") || filepath.Clean(endpoint) != endpoint {
		return "", networkmsg.Error("legacy_transport", nil)
	}
	return endpoint, nil
}

func listenSwitch(address string) (net.Listener, error) {
	if err := privsock.Prepare(address); err != nil {
		return nil, err
	}
	// Never unlink another switch's socket.
	return net.Listen("unix", address)
}
