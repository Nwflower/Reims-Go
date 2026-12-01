//go:build !windows

package app

import "os/exec"

func hideSubprocessWindow(cmd *exec.Cmd) {}
