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
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	uiHealthInterval     = 30 * time.Second
	uiHealthStaleAfter   = 25 * time.Second
	uiHealthPingTimeout  = 5 * time.Second
	uiReloadCooldown     = 20 * time.Second
	maxConsecutiveReload = 3
)

type uiHealthState struct {
	mu                sync.Mutex
	windowHidden      bool
	suspended         bool
	ready             bool
	lastAliveAt       time.Time
	lastReloadAt      time.Time
	consecutiveReload int
	probing           bool
}

func (a *App) setWindowHidden(hidden bool) {
	a.shell.uiHealth.mu.Lock()
	a.shell.uiHealth.windowHidden = hidden
	if !hidden {
		a.shell.uiHealth.suspended = false
	}
	a.shell.uiHealth.mu.Unlock()
}

func (a *App) noteUIAlive() {
	a.shell.uiHealth.mu.Lock()
	a.shell.uiHealth.ready = true
	a.shell.uiHealth.lastAliveAt = time.Now()
	a.shell.uiHealth.consecutiveReload = 0
	a.shell.uiHealth.mu.Unlock()
}

func (a *App) onSystemSuspend() {
	a.shell.uiHealth.mu.Lock()
	a.shell.uiHealth.suspended = true
	a.shell.uiHealth.mu.Unlock()
}

func (a *App) onSystemResume() {
	a.shell.uiHealth.mu.Lock()
	a.shell.uiHealth.suspended = false
	hidden := a.shell.uiHealth.windowHidden
	a.shell.uiHealth.mu.Unlock()
	if !hidden {
		a.scheduleUIHealthProbe("system resume", 2*time.Second)
	}
}

func (a *App) startUIHealthWatchdog(ctx context.Context) {
	if a.ctx == nil {
		return
	}
	wailsRuntime.EventsOn(a.ctx, "reims:ui-pong", func(_ ...any) {
		a.noteUIAlive()
	})
	wailsRuntime.EventsOn(a.ctx, "reims:ui-error", func(args ...any) {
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
	go a.watchUIHealth(ctx)
}

func (a *App) watchUIHealth(ctx context.Context) {
	ticker := time.NewTicker(uiHealthInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.shell.uiHealth.mu.Lock()
			shouldProbe := a.shell.uiHealth.ready &&
				!a.shell.uiHealth.windowHidden &&
				!a.shell.uiHealth.suspended &&
				time.Since(a.shell.uiHealth.lastAliveAt) > uiHealthStaleAfter
			a.shell.uiHealth.mu.Unlock()
			if shouldProbe {
				a.probeUIHealth(ctx, "periodic watchdog")
			}
		}
	}
}

func (a *App) scheduleUIHealthProbe(reason string, delay time.Duration) {
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		a.probeUIHealth(a.baseCtx(), reason)
	}()
}

// probeUIHealth pings the WebView2 frontend and reloads the app if the window is
// visible, unminimized, and completely unresponsive (e.g. WebView2 renderer crash).
func (a *App) probeUIHealth(ctx context.Context, reason string) {
	if a.ctx == nil {
		return
	}
	a.shell.uiHealth.mu.Lock()
	if !a.shell.uiHealth.ready || a.shell.uiHealth.windowHidden || a.shell.uiHealth.suspended || a.shell.uiHealth.probing {
		a.shell.uiHealth.mu.Unlock()
		return
	}
	if time.Since(a.shell.uiHealth.lastReloadAt) < uiReloadCooldown || a.shell.uiHealth.consecutiveReload >= maxConsecutiveReload {
		a.shell.uiHealth.mu.Unlock()
		return
	}
	a.shell.uiHealth.probing = true
	pingSentAt := time.Now()
	a.shell.uiHealth.mu.Unlock()

	defer func() {
		a.shell.uiHealth.mu.Lock()
		a.shell.uiHealth.probing = false
		a.shell.uiHealth.mu.Unlock()
	}()

	if wailsRuntime.WindowIsMinimised(a.ctx) {
		return
	}
	a.emit("reims:ui-ping", pingSentAt.UnixMilli())

	timer := time.NewTimer(uiHealthPingTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	if wailsRuntime.WindowIsMinimised(a.ctx) {
		return
	}
	a.shell.uiHealth.mu.Lock()
	if a.shell.uiHealth.windowHidden || a.shell.uiHealth.suspended || !a.shell.uiHealth.lastAliveAt.Before(pingSentAt) {
		a.shell.uiHealth.mu.Unlock()
		return
	}
	a.shell.uiHealth.lastReloadAt = time.Now()
	a.shell.uiHealth.consecutiveReload++
	attempt := a.shell.uiHealth.consecutiveReload
	a.shell.uiHealth.mu.Unlock()

	msg := fmt.Sprintf("WebView2 renderer unresponsive (%s, attempt %d/%d); reloading UI", reason, attempt, maxConsecutiveReload)
	a.emitLog("ui", msg)
	a.appendUICrashLog(msg)
	wailsRuntime.WindowReloadApp(a.ctx)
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
