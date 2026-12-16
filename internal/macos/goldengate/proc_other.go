//go:build !windows

package goldengate

import (
	"errors"
	"os/exec"
)

type ggProcess struct {
	PID int `json:"pid"`
}

func ggStartProcess(*exec.Cmd, string) (int, error) {
	return 0, errors.New("Golden Gate macOS 27 driver only runs on Windows")
}

func ggLiveProcess(string) (ggProcess, error) { return ggProcess{}, nil }

func (ggProcess) kill() error { return nil }

func checkExternalRuntimeStopped(string) error { return nil }
