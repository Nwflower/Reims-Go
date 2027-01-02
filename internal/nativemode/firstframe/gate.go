// Package firstframe implements the dual-runtime FirstFrameGate specified in
// docs/specs/native-mode-windows-v1.md: waiting for real first-frame
// presentation keyed by window generation on newer runtimes while cleanly
// degrading to explicit heuristic fallback on older runtimes without ever
// dismissing an overlay on `ready` alone.
package firstframe

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrTimeout indicates the first-frame gate elapsed without confirmation.
	ErrTimeout = errors.New("timed out waiting for first guest frame")
	// ErrDisconnected indicates the runtime control stream closed before first frame.
	ErrDisconnected = errors.New("runtime control stream closed before first frame")
)

// Mode distinguishes verified engine presentation from heuristic fallback.
type Mode string

const (
	ModeVerified          Mode = "verified"
	ModeHeuristicFallback Mode = "heuristic_fallback"
)

// Event represents a normalized display lifecycle event from the runtime.
type Event struct {
	Kind                string // "display.first_frame" | "display.window_state"
	WindowGen           uint64
	Width               int
	Height              int
	FrameCount          uint64
	WindowCreated       bool
	Fullscreen          bool
	FullscreenPresented bool
}

// ProbeSnapshot captures one polled display/window state for heuristic fallback
// or post-event geometry verification.
type ProbeSnapshot struct {
	WindowGen            uint64
	Width                int
	Height               int
	Active               bool
	FrameCount           uint64
	WindowCreated        bool
	WindowVisible        bool // must be true and non-minimized (AllowMinimizedRestored=false)
	FullscreenLayoutDone bool
	FullscreenPresented  bool
}

// Result records why and under which confidence mode the gate released.
type Result struct {
	Mode       Mode
	WindowGen  uint64
	Width      int
	Height     int
	FrameCount uint64
}

// Config configures one Wait invocation.
type Config struct {
	// SupportsFirstFrameEvent selects verified mode when true, or explicit
	// heuristic_fallback when false (older runtimes / QEMU).
	SupportsFirstFrameEvent bool
	// RequireFullscreen enforces fullscreen geometry/presentation confirmation.
	RequireFullscreen bool
	// Timeout bounds waiting before returning ErrTimeout (caller enters PreFrameEscape).
	Timeout time.Duration
	// PollInterval controls fallback polling cadence (default 100ms).
	PollInterval time.Duration
	// InitialWindowGen and InitialLatch seed verified mode atomically from the
	// control bus snapshot so a first frame evicted from the event ring is never lost.
	InitialWindowGen uint64
	InitialLatch     *Event
	// AuthoritativeSnapshot, when provided, resynchronizes verified mode against
	// the control bus's mutex-protected state on every tick and before/after Probe,
	// recovering from post-subscribe channel overflow (both dropped first frames
	// and dropped window rebuild invalidations).
	AuthoritativeSnapshot func() (latch *Event, currentGen uint64, closed bool)
	// Events delivers asynchronous runtime display events; closing signals disconnect.
	Events <-chan Event
	// Probe queries current display + host window state (used for fallback polling
	// and to verify host window geometry once an event arrives).
	Probe func(ctx context.Context) (ProbeSnapshot, error)
}

// Wait blocks until the first frame is confirmed for the active window
// generation, or until ctx is canceled, Events closes, or Timeout elapses.
func Wait(ctx context.Context, cfg Config) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}

	if cfg.SupportsFirstFrameEvent && cfg.Events != nil {
		return waitVerified(ctx, cfg, pollInterval)
	}
	return waitHeuristic(ctx, cfg, pollInterval)
}

func waitVerified(ctx context.Context, cfg Config, pollInterval time.Duration) (Result, error) {
	currentGen := cfg.InitialWindowGen
	windowActive := currentGen > 0 && cfg.InitialLatch != nil && cfg.InitialLatch.WindowGen == currentGen && cfg.InitialLatch.WindowCreated
	var latched *Event
	if windowActive {
		cp := *cfg.InitialLatch
		latched = &cp
	}

	syncAuthoritative := func() error {
		if cfg.AuthoritativeSnapshot == nil {
			return nil
		}
		authLatch, authGen, closed := cfg.AuthoritativeSnapshot()
		if closed {
			return ErrDisconnected
		}
		if authGen >= currentGen {
			currentGen = authGen
		}
		if authLatch != nil && authGen > 0 && authLatch.WindowGen == currentGen && authLatch.WindowCreated {
			cp := *authLatch
			latched = &cp
			windowActive = true
		} else {
			latched = nil
		}
		return nil
	}

	latchValid := func(ev *Event, gen uint64) bool {
		if gen == 0 || !windowActive || ev == nil || ev.WindowGen != gen {
			return false
		}
		if !ev.WindowCreated || ev.FrameCount < 1 || ev.Width <= 0 || ev.Height <= 0 {
			return false
		}
		if cfg.RequireFullscreen && !ev.FullscreenPresented {
			return false
		}
		return true
	}

	checkLatched := func() (Result, bool, error) {
		if err := syncAuthoritative(); err != nil {
			return Result{}, false, err
		}
		if !latchValid(latched, currentGen) {
			return Result{}, false, nil
		}
		checkedGen := currentGen
		if cfg.Probe != nil {
			snap, err := cfg.Probe(ctx)
			if err != nil {
				if errors.Is(err, ErrDisconnected) {
					return Result{}, false, ErrDisconnected
				}
				return Result{}, false, nil
			}
			// Strict generation match: never bypass when snap.WindowGen == 0.
			if snap.WindowGen != checkedGen || !snap.WindowVisible {
				return Result{}, false, nil
			}
			if cfg.RequireFullscreen && !snap.FullscreenLayoutDone {
				return Result{}, false, nil
			}
		}
		// Re-verify full latch invariants against authoritative bus state after
		// Probe so an in-flight rebuild, same-gen revocation, or disconnect cannot pass.
		if err := syncAuthoritative(); err != nil {
			return Result{}, false, err
		}
		if currentGen != checkedGen || !latchValid(latched, checkedGen) {
			return Result{}, false, nil
		}
		return Result{
			Mode:       ModeVerified,
			WindowGen:  checkedGen,
			Width:      latched.Width,
			Height:     latched.Height,
			FrameCount: latched.FrameCount,
		}, true, nil
	}

	if res, ok, err := checkLatched(); err != nil {
		return Result{}, err
	} else if ok {
		return res, nil
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case ev, ok := <-cfg.Events:
			if !ok {
				return Result{}, ErrDisconnected
			}
			switch ev.Kind {
			case "display.window_state":
				if ev.WindowGen == 0 || ev.WindowGen < currentGen {
					continue
				}
				if ev.WindowGen > currentGen {
					currentGen = ev.WindowGen
					windowActive = ev.WindowCreated
					latched = nil
				} else {
					windowActive = ev.WindowCreated
					if !ev.WindowCreated {
						latched = nil
					}
				}
			case "display.first_frame":
				// First frame cannot establish a generation on its own; it must
				// match an active display.window_state with positive WindowGen.
				if ev.WindowGen == 0 || currentGen == 0 || ev.WindowGen != currentGen || !windowActive {
					continue
				}
				cp := ev
				latched = &cp
				if res, ok, err := checkLatched(); err != nil {
					return Result{}, err
				} else if ok {
					return res, nil
				}
			}
		case <-ticker.C:
			if res, ok, err := checkLatched(); err != nil {
				return Result{}, err
			} else if ok {
				return res, nil
			}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return Result{}, ErrTimeout
			}
			return Result{}, ctx.Err()
		}
	}
}

func waitHeuristic(ctx context.Context, cfg Config, pollInterval time.Duration) (Result, error) {
	if cfg.Probe == nil {
		return Result{}, errors.New("firstframe heuristic mode requires Probe")
	}
	check := func() (Result, bool, error) {
		snap, err := cfg.Probe(ctx)
		if errors.Is(err, ErrDisconnected) {
			return Result{}, false, ErrDisconnected
		}
		if err != nil {
			return Result{}, false, nil
		}
		if !snap.Active || snap.FrameCount < 1 || snap.Width <= 0 || snap.Height <= 0 {
			return Result{}, false, nil
		}
		if !snap.WindowCreated || !snap.WindowVisible {
			return Result{}, false, nil
		}
		if cfg.RequireFullscreen && !snap.FullscreenLayoutDone {
			return Result{}, false, nil
		}
		return Result{
			Mode:       ModeHeuristicFallback,
			WindowGen:  snap.WindowGen,
			Width:      snap.Width,
			Height:     snap.Height,
			FrameCount: snap.FrameCount,
		}, true, nil
	}

	if res, ok, err := check(); ok || err != nil {
		return res, err
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case _, ok := <-cfg.Events:
			if !ok && cfg.Events != nil {
				return Result{}, ErrDisconnected
			}
		case <-ticker.C:
			if res, ok, err := check(); ok || err != nil {
				return res, err
			}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return Result{}, ErrTimeout
			}
			return Result{}, ctx.Err()
		}
	}
}
