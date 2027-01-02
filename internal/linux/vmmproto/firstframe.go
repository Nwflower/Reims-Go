package vmmproto

import (
	"context"
	"time"

	"github.com/Nwflower/reims-go/internal/host/window"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
)

// HostVisibleDisplayHWND finds the non-minimized scanout window for pid.
func HostVisibleDisplayHWND(pid uint32) uintptr {
	if pid == 0 {
		return 0
	}
	return window.FindProcessDisplayWindow([]uint32{pid}, window.DisplayWindowFilter{
		MinWidth:               480,
		MinHeight:              300,
		AllowMinimizedRestored: false,
	})
}

func toFirstFrameEvent(ev ControlEvent) firstframe.Event {
	return firstframe.Event{
		Kind:                ev.Event,
		WindowGen:           ev.WindowGen,
		Width:               ev.Width,
		Height:              ev.Height,
		FrameCount:          ev.FrameCount,
		WindowCreated:       ev.WindowCreated,
		Fullscreen:          ev.Fullscreen,
		FullscreenPresented: ev.FullscreenPresented,
	}
}

// HostWindowStateProbe reports host-verified window visibility and borderless
// fullscreen layout for the exact same non-minimized HWND belonging to pid.
type HostWindowStateProbe func(pid uint32) (hwnd uint64, visible bool, fullscreen bool)

// DefaultHostWindowStateProbe queries the host OS for pid's visible
// non-minimized display window and checks whether that exact HWND is borderless
// fullscreen.
func DefaultHostWindowStateProbe(pid uint32) (uint64, bool, bool) {
	hwnd := HostVisibleDisplayHWND(pid)
	if hwnd == 0 {
		return 0, false, false
	}
	return uint64(hwnd), true, window.IsWindowBorderlessFullscreen(hwnd)
}

// WaitClientFirstFrame runs the canonical v1.5 FirstFrameGate against client
// with authoritative snapshot resync and independent host window verification.
func WaitClientFirstFrame(
	ctx context.Context,
	client *ControlClient,
	pid uint32,
	requireFullscreen bool,
	timeout time.Duration,
	stillPinned func() bool,
	hostProbe HostWindowStateProbe,
) (firstframe.Result, error) {
	if client == nil {
		return firstframe.Result{}, firstframe.ErrDisconnected
	}
	if hostProbe == nil {
		hostProbe = DefaultHostWindowStateProbe
	}
	isAlive := func() bool {
		if client.isDone() {
			return false
		}
		if stillPinned != nil && !stillPinned() {
			return false
		}
		return true
	}

	rawEvents, initialLatch, initialGen, unsub := client.SubscribeEventsWithSnapshot()
	defer unsub()

	var ffInitial *firstframe.Event
	if initialLatch != nil {
		cp := toFirstFrameEvent(*initialLatch)
		ffInitial = &cp
	}

	bridged := make(chan firstframe.Event, MaxControlEventRing+16)
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridged)
		for {
			select {
			case ev, ok := <-rawEvents:
				if !ok {
					return
				}
				if ev.Event != "display.first_frame" && ev.Event != "display.window_state" {
					continue
				}
				select {
				case bridged <- toFirstFrameEvent(ev):
				case <-bridgeDone:
					return
				}
			case <-bridgeDone:
				return
			}
		}
	}()
	defer close(bridgeDone)

	verifiedCapable := client.HasCapability("display.first_frame") &&
		client.HasCapability("display.window_state")

	res, err := firstframe.Wait(ctx, firstframe.Config{
		SupportsFirstFrameEvent: verifiedCapable,
		RequireFullscreen:       requireFullscreen,
		Timeout:                 timeout,
		InitialWindowGen:        initialGen,
		InitialLatch:            ffInitial,
		Events:                  bridged,
		AuthoritativeSnapshot: func() (*firstframe.Event, uint64, bool) {
			if !isAlive() {
				return nil, 0, true
			}
			ev, gen, closed := client.AuthoritativeFirstFrameSnapshot()
			if closed {
				return nil, gen, true
			}
			if ev == nil {
				return nil, gen, false
			}
			cp := toFirstFrameEvent(*ev)
			return &cp, gen, false
		},
		Probe: func(pCtx context.Context) (firstframe.ProbeSnapshot, error) {
			if !isAlive() || client.isStreamClosed() {
				return firstframe.ProbeSnapshot{}, firstframe.ErrDisconnected
			}
			info, infoErr := client.DisplayInfo(pCtx)
			if infoErr != nil {
				if !isAlive() || client.isStreamClosed() {
					return firstframe.ProbeSnapshot{}, firstframe.ErrDisconnected
				}
				return firstframe.ProbeSnapshot{}, infoErr
			}
			hostHWND, hostVisible, hostFullscreen := hostProbe(pid)
			// Bind host visibility & fullscreen geometry strictly to the engine's
			// reported HWND whenever info.HWND is non-zero so a second window on the
			// same PID can never satisfy the guest window's gate (P2-2).
			if info.HWND != 0 && hostHWND != info.HWND {
				hostVisible = false
				hostFullscreen = false
			}
			fsPresented := false
			if ff, winGen, ok := client.FirstFrameSnapshot(); ok && winGen > 0 && info.WindowGen == winGen {
				fsPresented = ff.FullscreenPresented
			}
			return firstframe.ProbeSnapshot{
				WindowGen:            info.WindowGen,
				Width:                info.Width,
				Height:               info.Height,
				Active:               info.Active,
				FrameCount:           info.FrameCount,
				WindowCreated:        info.WindowCreated || hostVisible,
				WindowVisible:        hostVisible,
				FullscreenLayoutDone: hostFullscreen,
				FullscreenPresented:  fsPresented,
			}, nil
		},
	})
	if err != nil {
		return firstframe.Result{}, err
	}
	if !isAlive() {
		return firstframe.Result{}, firstframe.ErrDisconnected
	}
	return res, nil
}
