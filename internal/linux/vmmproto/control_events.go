package vmmproto

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
)

const MaxControlEventRing = 64

// RPCError preserves structured Control Plane v1 error codes while formatting
// identically to legacy plain-string RPC errors.
type RPCError struct {
	Code    string
	Message string
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("reims-vmm rpc error: %s", e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("reims-vmm rpc error: %s", e.Code)
	}
	return "reims-vmm rpc error"
}

// ControlEvent carries an asynchronous JSON-lines event emitted by reims-vmm
// (display.first_frame, display.window_state, input.hotkey, state).
type ControlEvent struct {
	Event               string `json:"event"`
	WindowGen           uint64 `json:"window_gen,omitempty"`
	Width               int    `json:"width,omitempty"`
	Height              int    `json:"height,omitempty"`
	FrameCount          uint64 `json:"frame_count,omitempty"`
	WindowCreated       bool   `json:"window_created,omitempty"`
	Fullscreen          bool   `json:"fullscreen,omitempty"`
	FullscreenPresented bool   `json:"fullscreen_presented,omitempty"`
	HWND                uint64 `json:"hwnd,omitempty"`
	Action              string `json:"action,omitempty"`
	Hotkey              string `json:"hotkey,omitempty"`
	State               string `json:"state,omitempty"`
	Reason              string `json:"reason,omitempty"`
}

// GracefulOutcome classifies the three possible write/delivery states of a
// single-shot ACPI shutdown request so callers never double-inject ACPI.
type GracefulOutcome uint8

const (
	GracefulNotSent GracefulOutcome = iota
	GracefulSentAck
	GracefulIndeterminate
)

func isKnownControlEvent(name string) bool {
	switch name {
	case "display.first_frame", "display.window_state", "input.hotkey", "state":
		return true
	default:
		return false
	}
}

type controlEventBus struct {
	onUnknown        func(string)
	mu               sync.Mutex
	ring             [MaxControlEventRing]ControlEvent
	head, count      int
	subs             map[uint64]chan ControlEvent
	nextSubID        uint64
	currentWindowGen uint64
	windowCreated    bool
	hasFirstFrame    bool
	firstFrameLatch  ControlEvent
	closed           bool
	unknownEvents    atomic.Uint64
}

func (b *controlEventBus) record(ev ControlEvent) {
	if !isKnownControlEvent(ev.Event) {
		b.unknownEvents.Add(1)
		if b.onUnknown != nil {
			b.onUnknown(ev.Event)
		}
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	switch ev.Event {
	case "display.window_state":
		// Positive window_gen is required; reject zero or stale generation.
		if ev.WindowGen == 0 || ev.WindowGen < b.currentWindowGen {
			b.mu.Unlock()
			return
		}
		if ev.WindowGen > b.currentWindowGen {
			b.currentWindowGen = ev.WindowGen
			b.windowCreated = ev.WindowCreated
			b.hasFirstFrame = false
			b.firstFrameLatch = ControlEvent{}
		} else {
			b.windowCreated = ev.WindowCreated
			if !ev.WindowCreated {
				b.hasFirstFrame = false
				b.firstFrameLatch = ControlEvent{}
			}
		}
	case "display.first_frame":
		// A verified first frame cannot invent a generation on its own; it must
		// match an active display.window_state (window_created=true) for the
		// exact positive currentWindowGen.
		if ev.WindowGen == 0 || b.currentWindowGen == 0 || ev.WindowGen != b.currentWindowGen || !b.windowCreated {
			b.mu.Unlock()
			return
		}
		if !ev.WindowCreated || ev.FrameCount < 1 || ev.Width <= 0 || ev.Height <= 0 {
			b.mu.Unlock()
			return
		}
		b.firstFrameLatch = ev
		b.hasFirstFrame = true
	}
	b.ring[(b.head+b.count)%len(b.ring)] = ev
	if b.count == len(b.ring) {
		b.head = (b.head + 1) % len(b.ring)
	} else {
		b.count++
	}
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
}

func (b *controlEventBus) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := b.subs
	b.subs = nil
	b.mu.Unlock()
	for _, ch := range subs {
		close(ch)
	}
}

func (b *controlEventBus) subscribeWithSnapshot() (<-chan ControlEvent, *ControlEvent, uint64, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan ControlEvent, MaxControlEventRing+16)
	curGen := b.currentWindowGen
	for i := 0; i < b.count; i++ {
		ev := b.ring[(b.head+i)%len(b.ring)]
		// Filter out stale pre-rebuild display.first_frame entries so a new
		// subscriber cannot observe an invalidated frame from an older window_gen.
		if ev.Event == "display.first_frame" && (!b.hasFirstFrame || (curGen > 0 && ev.WindowGen != curGen)) {
			continue
		}
		ch <- ev
	}
	var latch *ControlEvent
	if b.hasFirstFrame && b.windowCreated && b.currentWindowGen > 0 && b.firstFrameLatch.WindowGen == b.currentWindowGen {
		cp := b.firstFrameLatch
		latch = &cp
	}
	if b.closed {
		close(ch)
		return ch, latch, curGen, func() {}
	}
	if b.subs == nil {
		b.subs = make(map[uint64]chan ControlEvent)
	}
	b.nextSubID++
	id := b.nextSubID
	b.subs[id] = ch
	var once sync.Once
	return ch, latch, curGen, func() {
		once.Do(func() {
			b.mu.Lock()
			if sub, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(sub)
			}
			b.mu.Unlock()
		})
	}
}

func (b *controlEventBus) firstFrameSnapshot() (ControlEvent, uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.hasFirstFrame || !b.windowCreated || b.currentWindowGen == 0 || b.firstFrameLatch.WindowGen != b.currentWindowGen {
		return ControlEvent{}, b.currentWindowGen, false
	}
	return b.firstFrameLatch, b.currentWindowGen, true
}

func (b *controlEventBus) authoritativeSnapshot() (*ControlEvent, uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, b.currentWindowGen, true
	}
	if !b.hasFirstFrame || !b.windowCreated || b.currentWindowGen == 0 || b.firstFrameLatch.WindowGen != b.currentWindowGen {
		return nil, b.currentWindowGen, false
	}
	cp := b.firstFrameLatch
	return &cp, b.currentWindowGen, false
}

// AuthoritativeFirstFrameSnapshot returns the mutex-protected current first-frame
// latch, active window generation, and closed flag, surviving subscriber channel
// overflow in either direction (dropped first_frame or dropped invalidation).
func (c *ControlClient) AuthoritativeFirstFrameSnapshot() (*ControlEvent, uint64, bool) {
	if c.isStreamClosed() {
		_, gen, _ := c.events.authoritativeSnapshot()
		return nil, gen, true
	}
	return c.events.authoritativeSnapshot()
}

// UnknownEventCount reports how many unrecognized control events were safely
// logged and ignored during this session.
func (c *ControlClient) UnknownEventCount() uint64 {
	return c.events.unknownEvents.Load()
}

// SubscribeEvents returns a bounded channel seeded with current-generation
// events and closed when the control stream ends, plus an unsubscribe callback.
func (c *ControlClient) SubscribeEvents() (<-chan ControlEvent, func()) {
	ch, _, _, unsub := c.events.subscribeWithSnapshot()
	return ch, unsub
}

// SubscribeEventsWithSnapshot atomically returns the event stream alongside
// the authoritative first-frame latch and active window generation so callers
// never lose a first frame evicted from the ring buffer.
func (c *ControlClient) SubscribeEventsWithSnapshot() (<-chan ControlEvent, *ControlEvent, uint64, func()) {
	return c.events.subscribeWithSnapshot()
}

// FirstFrameSnapshot returns the latched display.first_frame event for the
// active window generation, along with the current window generation.
func (c *ControlClient) FirstFrameSnapshot() (ControlEvent, uint64, bool) {
	return c.events.firstFrameSnapshot()
}

// Capabilities returns the optional capabilities advertised by the engine in
// its hello response (empty on older runtimes).
func (c *ControlClient) Capabilities() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.capabilities...)
}

// HasCapability reports whether the engine advertised cap in hello.
func (c *ControlClient) HasCapability(capName string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range c.capabilities {
		if item == capName {
			return true
		}
	}
	return false
}

// RequestGracefulShutdown sends at most one ACPI shutdown request per session
// and waits up to waitTimeout for the VM to exit without forcing termination.
// Subsequent calls after an accepted or indeterminate attempt continue waiting
// on process exit without re-injecting ACPI.
func (c *ControlClient) RequestGracefulShutdown(ctx context.Context, waitTimeout time.Duration) (GracefulOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if waitTimeout <= 0 {
		waitTimeout = defaultACPIShutdownTimeout
	}
	if c.isDone() {
		return GracefulSentAck, nil
	}

	start := time.Now()
	var outcome GracefulOutcome
	if c.acpiClaimed.CompareAndSwap(false, true) {
		rpcCtx, cancel := context.WithTimeout(ctx, waitTimeout)
		attempted, err := c.callTracked(rpcCtx, "shutdown", map[string]any{"mode": "acpi"}, nil)
		cancel()
		if err == nil {
			outcome = GracefulSentAck
			c.acpiOutcome.Store(uint32(outcome))
		} else if c.isDone() {
			outcome = GracefulSentAck
			c.acpiOutcome.Store(uint32(outcome))
			return outcome, nil
		} else if !attempted {
			// Guaranteed never written to stdin: release single-shot claim.
			c.acpiClaimed.Store(false)
			return GracefulNotSent, err
		} else {
			// Write was authorized or reached the engine: keep single-shot claim
			// to forbid duplicate ACPI injection, and propagate engine RPC errors
			// while treating transport/timeout errors as indeterminate wait.
			outcome = GracefulIndeterminate
			c.acpiOutcome.Store(uint32(outcome))
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				return outcome, err
			}
		}
	} else {
		outcome = GracefulOutcome(c.acpiOutcome.Load())
		if outcome == GracefulNotSent {
			outcome = GracefulIndeterminate
		}
	}

	remaining := waitTimeout - time.Since(start)
	if remaining <= 0 {
		if c.isDone() {
			return outcome, nil
		}
		return outcome, driver.ErrGracefulShutdownTimeout
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-c.doneCh:
		return outcome, nil
	case <-ctx.Done():
		if c.isDone() {
			return outcome, nil
		}
		return outcome, ctx.Err()
	case <-timer.C:
		if c.isDone() {
			return outcome, nil
		}
		return outcome, driver.ErrGracefulShutdownTimeout
	}
}

// Shutdown sends a `shutdown` RPC with mode `"acpi"` or `"force"`.
func (c *ControlClient) Shutdown(ctx context.Context, mode string) error {
	if mode != "acpi" && mode != "force" {
		return fmt.Errorf("invalid shutdown mode %q", mode)
	}
	return c.Call(ctx, "shutdown", map[string]any{"mode": mode}, nil)
}

// ShutdownGraceful attempts a single-shot ACPI shutdown first and escalates to
// `force` ONLY when RequestGracefulShutdown explicitly returns ErrGracefulShutdownTimeout
// (never escalating on context cancellation or unrelated RPC errors).
// Interactive callers must use RequestGracefulShutdown directly.
func (c *ControlClient) ShutdownGraceful(ctx context.Context, acpiTimeout, forceTimeout time.Duration) error {
	if acpiTimeout <= 0 {
		acpiTimeout = defaultACPIShutdownTimeout
	}
	if forceTimeout <= 0 {
		forceTimeout = defaultForceShutdownTimeout
	}
	if c.isDone() {
		return nil
	}
	_, err := c.RequestGracefulShutdown(ctx, acpiTimeout)
	if err == nil || c.isDone() {
		return nil
	}
	if !errors.Is(err, driver.ErrGracefulShutdownTimeout) {
		return err
	}
	return c.ShutdownForce(ctx, forceTimeout)
}

// ShutdownForce sends `shutdown {"mode":"force"}` and falls back to Kill if the
// process does not terminate within forceTimeout.
func (c *ControlClient) ShutdownForce(ctx context.Context, forceTimeout time.Duration) error {
	if forceTimeout <= 0 {
		forceTimeout = defaultForceShutdownTimeout
	}
	if c.isDone() {
		return nil
	}
	fCtx, cancel := context.WithTimeout(ctx, forceTimeout)
	_ = c.Shutdown(fCtx, "force")
	cancel()

	if c.waitDone(forceTimeout) {
		return nil
	}
	killErr := c.Kill()
	if !c.waitDone(forceTimeout) {
		if killErr != nil {
			return fmt.Errorf("force stop reims-vmm: kill failed (%v) and process did not exit within %s", killErr, forceTimeout)
		}
		return fmt.Errorf("force stop reims-vmm: process did not exit within %s after kill", forceTimeout)
	}
	return nil
}
