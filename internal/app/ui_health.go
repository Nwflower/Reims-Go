package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/uihost"
)

type uiHealthState struct {
	mu           sync.Mutex
	windowHidden bool
}

func (h *uiHealthState) hidden() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.windowHidden
}

func (a *App) setWindowHidden(hidden bool) {
	a.shell.uiHealth.mu.Lock()
	a.shell.uiHealth.windowHidden = hidden
	a.shell.uiHealth.mu.Unlock()
	if !hidden {
		a.ui.Current().SetSuspended(false)
	}
}

func (a *App) onSystemSuspend() { a.ui.Current().SetSuspended(true) }
func (a *App) onSystemResume() {
	ui := a.ui.Current()
	ui.SetSuspended(false)
	if !a.shell.uiHealth.hidden() {
		ui.ScheduleProbe(watchdog(a, ui), "system resume", 2*time.Second)
	}
}

func watchdog(a *App, ui *uihost.Session) uihost.Watchdog {
	return uihost.Watchdog{
		Hidden: a.shell.uiHealth.hidden,
		Ping:   func(ts int64) { emitUI(ui, "reims:ui-ping", ts) },
		Report: func(msg string) { a.emitLog("ui", msg); a.appendUICrashLog(msg) },
	}
}

func (a *App) startUIHealthWatchdog(ctx context.Context) {
	ui := a.ui.Current()
	if !ui.IsAlive() {
		return
	}
	ui.EventsOn("reims:ui-pong", func(...any) { ui.NoteAlive() })
	ui.EventsOn("reims:ui-error", func(args ...any) {
		var parts []string
		for _, arg := range args {
			if s, ok := arg.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		if len(parts) == 0 {
			return
		}
		msg := host.RedactText(strings.Join(parts, " | "))
		a.emitLog("ui", "Frontend error: "+msg)
		a.appendUICrashLog(msg)
	})
	go ui.Watch(ctx, watchdog(a, ui))
}

func (a *App) appendUICrashLog(msg string) {
	// The message already went to the log panel; the file copy waits until a
	// data folder is chosen and writable (internal/dataroot).
	if !a.dataRootUsable() {
		return
	}
	a.mu.Lock()
	root := ""
	if a.cfg != nil {
		root = a.cfg.DataRoot
	}
	a.mu.Unlock()
	if strings.TrimSpace(root) == "" {
		return
	}
	logDir := filepath.Join(root, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return
	}
	logPath := filepath.Join(logDir, "ui-health.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() >= 1<<20 {
		_ = os.Rename(logPath, logPath+".1")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), msg)
}
