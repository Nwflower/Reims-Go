//go:build !windows

package installer

import "os/exec"

func configureCmd(*exec.Cmd) {}
