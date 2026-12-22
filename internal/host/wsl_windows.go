//go:build windows

package host

import (
	"context"
	"os/exec"
	"strings"
	"time"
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--status")
	HideConsole(cmd)
	if err := cmd.Run(); err != nil {
		detail := "wsl.exe --status failed"
		if ctx.Err() != nil {
			detail = "wsl.exe --status timed out"
		}
		return &WSLStatus{
			State:   NotReady,
			Ready:   false,
			ExePath: exe,
			Detail:  detail,
		}
	}
	return &WSLStatus{
		State:   Ready,
		Ready:   true,
		ExePath: exe,
	}
}
