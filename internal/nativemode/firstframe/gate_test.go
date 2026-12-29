package firstframe

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitVerifiedInvalidatesLatchOnWindowRebuild(t *testing.T) {
	events := make(chan Event, 8)
	var probeGen atomic.Uint64
	probeGen.Store(2)

	// Old window_gen 1 state + frame arrives, followed by rebuild to window_gen 2 before release.
	events <- Event{
		Kind:          "display.window_state",
		WindowGen:     1,
		WindowCreated: true,
		Fullscreen:    true,
	}
	events <- Event{
		Kind:                "display.first_frame",
		WindowGen:           1,
		Width:               1920,
		Height:              1080,
		FrameCount:          1,
		WindowCreated:       true,
		FullscreenPresented: true,
	}
	events <- Event{
		Kind:          "display.window_state",
		WindowGen:     2,
		WindowCreated: true,
		Fullscreen:    true,
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		events <- Event{
			Kind:                "display.first_frame",
			WindowGen:           2,
			Width:               2560,
			Height:              1440,
			FrameCount:          1,
			WindowCreated:       true,
			FullscreenPresented: true,
		}
	}()

	res, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 time.Second,
		Events:                  events,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{
				WindowGen:            probeGen.Load(),
				WindowVisible:        true,
				FullscreenLayoutDone: true,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Wait verified: %v", err)
	}
	if res.Mode != ModeVerified || res.WindowGen != 2 || res.Width != 2560 {
		t.Fatalf("unexpected verified result: %+v", res)
	}
}

func TestWaitVerifiedRejectsZeroGenOrphanFirstFrameAndZeroProbeGen(t *testing.T) {
	// 1. Orphan display.first_frame (zero gen or without window_state) must NOT release.
	events := make(chan Event, 8)
	events <- Event{
		Kind:                "display.first_frame",
		WindowGen:           0,
		Width:               1920,
		Height:              1080,
		FrameCount:          1,
		WindowCreated:       true,
		FullscreenPresented: true,
	}
	events <- Event{
		Kind:                "display.first_frame",
		WindowGen:           1,
		Width:               1920,
		Height:              1080,
		FrameCount:          1,
		WindowCreated:       true,
		FullscreenPresented: true,
	}
	if _, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 60 * time.Millisecond,
		PollInterval:            15 * time.Millisecond,
		Events:                  events,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{WindowGen: 1, WindowVisible: true, FullscreenLayoutDone: true}, nil
		},
	}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("orphan/zero-gen first_frame err = %v, want ErrTimeout", err)
	}

	// 2. Probe returning WindowGen==0 must NOT bypass strict WindowGen equality.
	events2 := make(chan Event, 4)
	events2 <- Event{Kind: "display.window_state", WindowGen: 1, WindowCreated: true, Fullscreen: true}
	events2 <- Event{Kind: "display.first_frame", WindowGen: 1, Width: 1920, Height: 1080, FrameCount: 1, WindowCreated: true, FullscreenPresented: true}
	if _, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 60 * time.Millisecond,
		PollInterval:            15 * time.Millisecond,
		Events:                  events2,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{WindowGen: 0, WindowVisible: true, FullscreenLayoutDone: true}, nil
		},
	}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("zero ProbeSnapshot.WindowGen err = %v, want ErrTimeout", err)
	}
}

func TestWaitVerifiedRecoversFromOverflowAndPostProbeInvalidation(t *testing.T) {
	// Case A: Events channel delivers nothing (simulating post-subscribe overflow),
	// while AuthoritativeSnapshot advances to gen 2 with a valid first frame.
	silentEvents := make(chan Event)
	var authReady atomic.Bool
	go func() {
		time.Sleep(25 * time.Millisecond)
		authReady.Store(true)
	}()
	res, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 time.Second,
		PollInterval:            15 * time.Millisecond,
		Events:                  silentEvents,
		AuthoritativeSnapshot: func() (*Event, uint64, bool) {
			if !authReady.Load() {
				return nil, 1, false
			}
			return &Event{
				Kind:                "display.first_frame",
				WindowGen:           2,
				Width:               2560,
				Height:              1440,
				FrameCount:          1,
				WindowCreated:       true,
				FullscreenPresented: true,
			}, 2, false
		},
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{WindowGen: 2, WindowVisible: true, FullscreenLayoutDone: true}, nil
		},
	})
	if err != nil || res.Mode != ModeVerified || res.WindowGen != 2 || res.Width != 2560 {
		t.Fatalf("overflow recovery = (%+v, %v), want verified gen=2", res, err)
	}

	// Case B: In-flight rebuild invalidates gen 1 during Probe -> must NOT release on gen 1.
	eventsB := make(chan Event, 4)
	eventsB <- Event{Kind: "display.window_state", WindowGen: 1, WindowCreated: true, Fullscreen: true}
	eventsB <- Event{Kind: "display.first_frame", WindowGen: 1, Width: 1920, Height: 1080, FrameCount: 1, WindowCreated: true, FullscreenPresented: true}
	var stage atomic.Int32
	resB, errB := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 time.Second,
		PollInterval:            15 * time.Millisecond,
		Events:                  eventsB,
		AuthoritativeSnapshot: func() (*Event, uint64, bool) {
			switch stage.Load() {
			case 0:
				return &Event{Kind: "display.first_frame", WindowGen: 1, Width: 1920, Height: 1080, FrameCount: 1, WindowCreated: true, FullscreenPresented: true}, 1, false
			case 1:
				// Rebuild happened while Probe(gen 1) ran -> gen 1 invalidated!
				return nil, 2, false
			default:
				return &Event{Kind: "display.first_frame", WindowGen: 2, Width: 3840, Height: 2160, FrameCount: 1, WindowCreated: true, FullscreenPresented: true}, 2, false
			}
		},
		Probe: func(context.Context) (ProbeSnapshot, error) {
			if stage.CompareAndSwap(0, 1) {
				go func() {
					time.Sleep(25 * time.Millisecond)
					stage.Store(2)
				}()
				return ProbeSnapshot{WindowGen: 1, WindowVisible: true, FullscreenLayoutDone: true}, nil
			}
			return ProbeSnapshot{WindowGen: 2, WindowVisible: true, FullscreenLayoutDone: true}, nil
		},
	})
	if errB != nil || resB.Mode != ModeVerified || resB.WindowGen != 2 || resB.Width != 3840 {
		t.Fatalf("post-probe invalidation = (%+v, %v), want verified gen=2 3840x2160", resB, errB)
	}
}

func TestWaitVerifiedRejectsSameGenFullscreenRevocationDuringProbe(t *testing.T) {
	// Same WindowGen=1 latch starts with FullscreenPresented=true, then during
	// Probe updates to FullscreenPresented=false. Must NOT release ModeVerified!
	events := make(chan Event, 4)
	events <- Event{Kind: "display.window_state", WindowGen: 1, WindowCreated: true, Fullscreen: true}
	events <- Event{Kind: "display.first_frame", WindowGen: 1, Width: 1920, Height: 1080, FrameCount: 1, WindowCreated: true, FullscreenPresented: true}

	var revoked atomic.Bool
	_, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 80 * time.Millisecond,
		PollInterval:            15 * time.Millisecond,
		Events:                  events,
		AuthoritativeSnapshot: func() (*Event, uint64, bool) {
			return &Event{
				Kind:                "display.first_frame",
				WindowGen:           1,
				Width:               1920,
				Height:              1080,
				FrameCount:          2,
				WindowCreated:       true,
				FullscreenPresented: !revoked.Load(),
			}, 1, false
		},
		Probe: func(context.Context) (ProbeSnapshot, error) {
			// Revoke fullscreen presentation on the same window_gen while Probe runs.
			revoked.Store(true)
			return ProbeSnapshot{WindowGen: 1, WindowVisible: true, FullscreenLayoutDone: true}, nil
		},
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("same-gen fullscreen revocation during Probe err = %v, want ErrTimeout", err)
	}
}

func TestWaitHeuristicDisconnectIsTerminal(t *testing.T) {
	for _, disconnectAt := range []int{1, 2} {
		calls := 0
		start := time.Now()
		_, err := Wait(context.Background(), Config{
			Timeout: time.Second, PollInterval: time.Millisecond,
			Probe: func(context.Context) (ProbeSnapshot, error) {
				calls++
				if calls == disconnectAt {
					return ProbeSnapshot{}, fmt.Errorf("runtime exit: %w", ErrDisconnected)
				}
				return ProbeSnapshot{}, errors.New("retryable")
			},
		})
		elapsed := time.Since(start)
		t.Logf("probe %d: %v in %s", calls, err, elapsed)
		if err != ErrDisconnected || calls != disconnectAt || elapsed >= 200*time.Millisecond {
			t.Fatalf("expected immediate disconnect on probe %d", disconnectAt)
		}
	}
}

func TestWaitHeuristicFallbackRequiresVisibleWindowAndFrames(t *testing.T) {
	var calls atomic.Int32
	res, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: false,
		RequireFullscreen:       true,
		Timeout:                 time.Second,
		PollInterval:            15 * time.Millisecond,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			n := calls.Add(1)
			switch n {
			case 1:
				// Minimized window must NOT satisfy gate.
				return ProbeSnapshot{Active: true, FrameCount: 1, Width: 1280, Height: 720, WindowCreated: true, WindowVisible: false, FullscreenLayoutDone: true}, nil
			case 2:
				// Zero frames must NOT satisfy gate.
				return ProbeSnapshot{Active: true, FrameCount: 0, Width: 1280, Height: 720, WindowCreated: true, WindowVisible: true, FullscreenLayoutDone: true}, nil
			default:
				return ProbeSnapshot{Active: true, FrameCount: 3, Width: 1280, Height: 720, WindowCreated: true, WindowVisible: true, FullscreenLayoutDone: true}, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("Wait heuristic: %v", err)
	}
	if res.Mode != ModeHeuristicFallback || res.FrameCount != 3 {
		t.Fatalf("unexpected heuristic result: %+v", res)
	}
}

func TestWaitDisconnectAndTimeout(t *testing.T) {
	closed := make(chan Event)
	close(closed)
	if _, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		Timeout:                 time.Second,
		Events:                  closed,
	}); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("closed events err = %v, want ErrDisconnected", err)
	}

	if _, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: false,
		Timeout:                 40 * time.Millisecond,
		PollInterval:            10 * time.Millisecond,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{Active: false}, nil
		},
	}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout err = %v, want ErrTimeout", err)
	}
}

func TestWaitVerifiedUsesInitialLatchAndRejectsStaleGen(t *testing.T) {
	events := make(chan Event, 4)
	res, err := Wait(context.Background(), Config{
		SupportsFirstFrameEvent: true,
		RequireFullscreen:       true,
		Timeout:                 time.Second,
		InitialWindowGen:        3,
		InitialLatch: &Event{
			Kind:                "display.first_frame",
			WindowGen:           3,
			Width:               3840,
			Height:              2160,
			FrameCount:          1,
			WindowCreated:       true,
			FullscreenPresented: true,
		},
		Events: events,
		Probe: func(context.Context) (ProbeSnapshot, error) {
			return ProbeSnapshot{
				WindowGen:            3,
				WindowVisible:        true,
				FullscreenLayoutDone: true,
			}, nil
		},
	})
	if err != nil || res.Mode != ModeVerified || res.WindowGen != 3 || res.Width != 3840 {
		t.Fatalf("Wait(InitialLatch) = (%+v, %v), want verified gen=3 3840x2160", res, err)
	}
}
