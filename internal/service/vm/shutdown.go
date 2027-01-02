package vm

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/driver"
)

// StopResult is only for standalone stops. A restart must still see the
// interruption so it never relaunches after an explicit force stop.
func StopResult(err error) error {
	if errors.Is(err, driver.ErrStopSuperseded) {
		return nil
	}
	return err
}

// ShutdownWaits tracks all graceful requests, including requests queued for
// the console. A hard stop must interrupt them before acquiring that console.
type ShutdownWaits struct {
	mu      sync.Mutex
	waiting map[*shutdownWait]struct{}
}

type shutdownWait struct {
	key    string
	cancel context.CancelCauseFunc
}

func (s *ShutdownWaits) Interrupt(ref driver.VMRef) {
	s.interrupt(ref.Key())
}

func (s *ShutdownWaits) InterruptAll() { s.interrupt("") }

func (s *ShutdownWaits) interrupt(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for w := range s.waiting {
		if key == "" || strings.EqualFold(key, w.key) {
			w.cancel(driver.ErrStopSuperseded)
		}
	}
}

// Run preserves the interruption for callers that would otherwise restart
// the guest even when the driver's shutdown completed at the same instant.
func (s *ShutdownWaits) Run(ctx context.Context, ref driver.VMRef, force bool, fn func(context.Context) error) error {
	if force {
		s.Interrupt(ref)
		return fn(ctx)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	w := &shutdownWait{ref.Key(), cancel}
	s.mu.Lock()
	if s.waiting == nil {
		s.waiting = make(map[*shutdownWait]struct{})
	}
	s.waiting[w] = struct{}{}
	s.mu.Unlock()
	defer cancel(nil)
	err := fn(ctx)
	s.mu.Lock()
	delete(s.waiting, w)
	s.mu.Unlock()
	if errors.Is(context.Cause(ctx), driver.ErrStopSuperseded) {
		return driver.ErrStopSuperseded
	}
	return err
}
