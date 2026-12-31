package reims

import (
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/helpprobe"
)

var captureProbe = helpprobe.New("set", "--capture", host.RunHidden)

// ReimsCTLAllowsSetCapture keeps the legacy option unless set --help
// successfully confirms that the runtime removed it.
func ReimsCTLAllowsSetCapture(binaryPath string, env []string) bool {
	ok, err := captureProbe.Check(binaryPath, env)
	return err != nil || ok
}

func (c *Client) AllowsSetCapture() bool {
	return ReimsCTLAllowsSetCapture(c.Binary, c.Env)
}
