package netuplink

import (
	"context"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin/uplink"
)

const syncTimeout = 2 * time.Minute

// Events a restore reports.
const (
	EventRestored      = "provider_restored"
	EventRestoreFailed = "provider_restore_failed"
	EventLost          = "provider_lost"
)

// Restore describes one running provider VM to bring back.
type Restore struct {
	Name string
	// Load reads the VM's current channel and record. It runs under the VM's
	// lock, so a switch that finished meanwhile is seen. An empty Provider means
	// the VM left provider mode.
	Load   func() (VM, error)
	Lookup func(ref string) (uplink.Registered, bool)
	Link   func() Link
	Report func(event string, err error)
}

// Restore attaches the VM's recorded uplink again after its Sidecar exited, its
// plugin returned or the manager restarted. It reports false only when an
// active provider failed and another pass may succeed. A held VM stays offline.
func (c *Controller) Restore(ctx context.Context, r Restore) (settled bool) {
	defer c.vms.Lock(r.Name)()
	key := keyOf(r.Name)
	vm, err := r.Load()
	if err != nil {
		// The channel cannot be read; only a cold start fixes that.
		r.Report(EventRestoreFailed, err)
		return true
	}
	if vm.Provider == "" {
		if err := c.release(ctx, key); err != nil {
			r.Report(EventRestoreFailed, err)
		}
		return true
	}
	if vm.Held || c.isHeld(key) {
		return true
	}
	p, ok := r.Lookup(vm.Provider)
	if !ok {
		if _, had := c.get(key); had {
			if err := c.release(ctx, key); err != nil {
				r.Report(EventRestoreFailed, err)
			}
			r.Report(EventLost, nil)
		}
		return true
	}
	if l, linked := c.get(key); linked && !l.stale && l.provider.Ref == vm.Provider {
		return true
	}
	if err := c.attach(ctx, vm, p); err != nil {
		r.Report(EventRestoreFailed, err)
		return false
	}
	link := r.Link()
	started := time.Now()
	err = link.SetLink(ctx, false)
	if err == nil {
		err = c.waitLinkDown(ctx, started)
	}
	if upErr := link.SetLink(context.WithoutCancel(ctx), true); err == nil {
		err = upErr
	}
	if err != nil {
		// The guest keeps its old lease until it renews; the channel is correct.
		r.Report(EventRestoreFailed, err)
		return true
	}
	r.Report(EventRestored, nil)
	return true
}

type syncState struct {
	mu             sync.Mutex
	running, again bool
	wake           chan struct{}
}

// retryDelay spaces the passes after a failed restore, long enough to outlast a
// crashed Sidecar's restart backoff.
func retryDelay(attempt int) (time.Duration, bool) {
	delays := [...]time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}
	if attempt >= len(delays) {
		return 0, false
	}
	return delays[attempt], true
}

// Resync marks the links of exitedPlugin stale and runs pass in the
// background. It takes no host lock, so plugin callbacks may call it. pass must
// read the host's current state on every run.
func (c *Controller) Resync(exitedPlugin string, pass func(context.Context) (retry bool)) {
	c.MarkStale(exitedPlugin)
	c.RequestSync(pass)
}

// RequestSync runs pass in the background. Requests that arrive during a pass
// run one more pass. pass reports whether a VM is worth another attempt, which
// happens on a bounded schedule.
func (c *Controller) RequestSync(pass func(context.Context) (retry bool)) {
	s := &c.sync
	s.mu.Lock()
	if s.running {
		s.again = true
		s.mu.Unlock()
		s.poke()
		return
	}
	s.running = true
	s.mu.Unlock()
	go s.run(pass, retryDelay)
}

func (s *syncState) run(pass func(context.Context) bool, delay func(int) (time.Duration, bool)) {
	attempt := 0
	for {
		ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
		failed := pass(ctx)
		cancel()
		wait, retryLeft := delay(attempt)
		s.mu.Lock()
		again := s.again
		s.again = false
		if !again && (!failed || !retryLeft) {
			s.running = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if again {
			attempt = 0
			continue
		}
		s.waitPoke(wait)
		attempt++
	}
}

func (s *syncState) wakeChannel() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wake == nil {
		s.wake = make(chan struct{}, 1)
	}
	return s.wake
}

// poke wakes a sync that waits to retry, so a new request runs at once.
func (s *syncState) poke() {
	select {
	case s.wakeChannel() <- struct{}{}:
	default:
	}
}

func (s *syncState) waitPoke(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-s.wakeChannel():
	}
}
