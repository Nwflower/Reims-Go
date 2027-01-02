package uihost

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Health state belongs to one session. A new window starts with no pending probe,
// no recorded pongs and a fresh reload budget.
type health struct {
	mu                        sync.Mutex
	ready, suspended, probing bool
	lastAlive, lastReload     time.Time
	reloads                   int
}

func (s *Session) NoteAlive() {
	if !s.IsAlive() {
		return
	}
	h := &s.health
	h.mu.Lock()
	h.ready, h.lastAlive, h.reloads = true, time.Now(), 0
	h.mu.Unlock()
}

func (s *Session) SetSuspended(suspended bool) {
	if !s.IsAlive() {
		return
	}
	h := &s.health
	h.mu.Lock()
	h.suspended = suspended
	h.mu.Unlock()
}

type Watchdog struct {
	Hidden func() bool
	Ping   func(int64)
	Report func(string)
}

func (s *Session) Watch(ctx context.Context, w Watchdog) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.Done():
			return
		case <-ticker.C:
			h := &s.health
			h.mu.Lock()
			stale := time.Since(h.lastAlive) > 25*time.Second
			h.mu.Unlock()
			if stale {
				s.probe(ctx, w, "periodic watchdog")
			}
		}
	}
}

func (s *Session) ScheduleProbe(w Watchdog, reason string, delay time.Duration) {
	if !s.IsAlive() {
		return
	}
	go func() {
		select {
		case <-s.Done():
		case <-time.After(delay):
			s.probe(s.ctx, w, reason)
		}
	}()
}

func (s *Session) probe(ctx context.Context, w Watchdog, reason string) {
	if !s.IsAlive() || w.Hidden() {
		return
	}
	h := &s.health
	h.mu.Lock()
	if !h.ready || h.suspended || h.probing || time.Since(h.lastReload) < 20*time.Second || h.reloads >= 3 {
		h.mu.Unlock()
		return
	}
	h.probing = true
	sent := time.Now()
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.probing = false; h.mu.Unlock() }()
	if s.WindowIsMinimised() {
		return
	}
	w.Ping(sent.UnixMilli())
	select {
	case <-ctx.Done():
		return
	case <-s.Done():
		return
	case <-time.After(5 * time.Second):
	}
	if s.WindowIsMinimised() || w.Hidden() {
		return
	}
	h.mu.Lock()
	if h.suspended || !h.lastAlive.Before(sent) {
		h.mu.Unlock()
		return
	}
	h.lastReload = time.Now()
	h.reloads++
	attempt := h.reloads
	h.mu.Unlock()
	w.Report(fmt.Sprintf("WebView2 renderer unresponsive (%s, attempt %d/%d); reloading UI", reason, attempt, 3))
	s.WindowReloadApp()
}
