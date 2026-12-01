//go:build !windows

package reims

import (
	"os/exec"
	"syscall"
)

func configureCmd(cmd *exec.Cmd) {}

func configureDetachedGUICmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
