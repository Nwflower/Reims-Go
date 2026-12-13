//go:build !windows

package vmstart

import (
	"context"
	"os/exec"
	"syscall"

	"github.com/Nwflower/reims-go/internal/executil"
)

// Other platforms have no Windows job policy to propagate.
func bridgeCommand(exe string, _ *syscall.SysProcAttr) *exec.Cmd {
	return executil.CommandHidden(context.Background(), exe, BridgeWorkerArg)
}
