//go:build !windows

package sidecarproc

import (
	"errors"
	"os"
	"os/exec"
)

func StartAppContainer(*exec.Cmd, [3]*os.File, *SidecarJob, string) (func(), error) {
	return nil, errors.New("AppContainer sandbox is only supported on Windows")
}
