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
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return &WSLStatus{
			State:   NotReady,
			Ready:   false,
			ExePath: exe,
			Detail:  "wsl.exe --status timed out",
		}
	}
	ready, needsFallback, detail := classifyWSLStatusOutput(err, out)
	if ready {
		return &WSLStatus{State: Ready, Ready: true, ExePath: exe}
	}
	if needsFallback {
		lctx, lcancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer lcancel()
		lcmd := exec.CommandContext(lctx, exe, "--list", "--quiet")
		HideConsole(lcmd)
		lout, lerr := lcmd.CombinedOutput()
		if lctx.Err() != nil {
			return &WSLStatus{State: NotReady, Ready: false, ExePath: exe, Detail: "wsl.exe --list --quiet timed out"}
		}
		if lReady, lDetail := classifyWSLListOutput(lerr, lout); lReady {
			return &WSLStatus{State: Ready, Ready: true, ExePath: exe}
		} else {
			detail = lDetail
		}
	}
	return &WSLStatus{
		State:   NotReady,
		Ready:   false,
		ExePath: exe,
		Detail:  detail,
	}
}
