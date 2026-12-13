package vmstart

import (
	"context"
	"os/exec"
	"syscall"

	"github.com/Nwflower/reims-go/internal/executil"
	"golang.org/x/sys/windows"
)

// Match the job policy QEMU actually obtained, including its access-denied fallback.
// Keep the worker's own hidden console and do not inherit unrelated process attributes.
func bridgeCommand(exe string, qemu *syscall.SysProcAttr) *exec.Cmd {
	cmd := executil.CommandHidden(context.Background(), exe, BridgeWorkerArg)
	if qemu != nil {
		cmd.SysProcAttr.CreationFlags |= qemu.CreationFlags & (windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB)
	}
	return cmd
}
