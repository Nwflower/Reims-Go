//go:build windows

package host

import (
	"os/exec"
	"strings"
)

func probeWSLPlatform() *WSLStatus {
	exe, err := exec.LookPath("wsl.exe")
	if err != nil || strings.TrimSpace(exe) == "" {
		return &WSLStatus{
			State:  NotReady,
			Ready:  false,
			Detail: "wsl.exe not found on PATH",
		}
	}
	return &WSLStatus{
		State:   Ready,
		Ready:   true,
		ExePath: exe,
	}
}
