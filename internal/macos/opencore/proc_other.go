//go:build !windows

package opencore

import "os/exec"

func configureCmd(_ *exec.Cmd) {}
