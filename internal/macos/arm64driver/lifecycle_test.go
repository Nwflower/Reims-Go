package arm64driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

type fakeManagedProc struct {
	state   fyrun.RuntimeState
	done    chan struct{}
	waited  atomic.Bool
	killed  atomic.Bool
	onKill  func()
}

func newFakeManagedProc() *fakeManagedProc {
	return &fakeManagedProc{done: make(chan struct{})}
}

func (p *fakeManagedProc) State() fyrun.RuntimeState { return p.state }

func (p *fakeManagedProc) Wait() (int, error) {
	<-p.done
	p.waited.Store(true)
	return 0, nil
}

func (p *fakeManagedProc) Kill() error {
	p.killed.Store(true)
	if p.onKill != nil {
		p.onKill()
	}
	return nil
}

func (p *fakeManagedProc) finish() {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
}

func TestRequestGracefulShutdownOnlyMapsTimeoutError(t *testing.T) {
	dir := t.TempDir()
	running := func(string) bool { return true }

	// 1. Timeout from fyrun.StopVM maps to driver.ErrGracefulShutdownTimeout.
	timeoutErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return fmt.Errorf("%w %s", fyrun.ErrShutdownTimeout, time.Second)
	})
	if !errors.Is(timeoutErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("timeout error = %v, want ErrGracefulShutdownTimeout", timeoutErr)
	}

	// 2. Context cancellation must NOT be disguised as ErrGracefulShutdownTimeout.
	cancelErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return context.Canceled
	})
	if !errors.Is(cancelErr, context.Canceled) || errors.Is(cancelErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("cancel error = %v, want context.Canceled without ErrGracefulShutdownTimeout", cancelErr)
	}

	// 3. Unverified process error must NOT be disguised as ErrGracefulShutdownTimeout.
	unverified := errors.New("refusing to stop an unverified FyRun process")
	gotErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return unverified
	})
	if !errors.Is(gotErr, unverified) || errors.Is(gotErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("unverified error = %v, want original error without ErrGracefulShutdownTimeout", gotErr)
	}
}

func TestFinishArm64ResumePreservesSnapshotUntilGuestRunning(t *testing.T) {
	t.Run("early exit preserves suspend snapshot", func(t *testing.T) {
		proc := newFakeManagedProc()
		proc.onKill = proc.finish
		discarded := false
		err := finishArm64Resume(
			t.Context(),
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				return fyrun.ConsoleStatus{State: "loading"}, nil
			},
			func() bool { return false },
			func() error { discarded = true; return nil },
			io.Discard,
		)
		if err == nil {
			t.Fatal("expected error when process exits before running")
		}
		if discarded {
			t.Fatal("suspend snapshot was discarded despite early exit")
		}
		if !proc.waited.Load() {
			t.Fatal("expected failed resume process to be reaped")
		}
	})

	t.Run("canceled context before running preserves suspend snapshot", func(t *testing.T) {
		proc := newFakeManagedProc()
		proc.onKill = proc.finish
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		discarded := false
		err := finishArm64Resume(
			ctx,
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				calls++
				if calls == 1 {
					cancel()
				}
				return fyrun.ConsoleStatus{State: "restoring"}, nil
			},
			func() bool { return true },
			func() error { discarded = true; return nil },
			io.Discard,
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if discarded {
			t.Fatal("suspend snapshot was discarded after canceled resume")
		}
	})

	t.Run("discards snapshot only after status reports running", func(t *testing.T) {
		proc := newFakeManagedProc()
		defer proc.finish()
		polls := 0
		discarded := 0
		err := finishArm64Resume(
			t.Context(),
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				polls++
				if polls < 2 {
					return fyrun.ConsoleStatus{State: "restoring"}, nil
				}
				return fyrun.ConsoleStatus{State: "running"}, nil
			},
			func() bool { return true },
			func() error { discarded++; return nil },
			io.Discard,
		)
		if err != nil {
			t.Fatalf("finishArm64Resume: %v", err)
		}
		if discarded != 1 || polls != 2 {
			t.Fatalf("discarded=%d polls=%d, want 1 and 2", discarded, polls)
		}
	})
}

func TestWaitHeadlessEACSProcessWaitsForExitOnTimeoutAndCancel(t *testing.T) {
	t.Run("timeout waits for process exit", func(t *testing.T) {
		proc := newFakeManagedProc()
		err := waitHeadlessEACSProcess(t.Context(), proc, t.TempDir(), 10*time.Millisecond, 25*time.Millisecond, func() error {
			go func() {
				time.Sleep(40 * time.Millisecond)
				proc.finish()
			}()
			return nil
		})
		if err != nil {
			t.Fatalf("waitHeadlessEACSProcess(timeout): %v", err)
		}
		if !proc.waited.Load() {
			t.Fatal("returned from timeout branch before child process finished exiting")
		}
	})

	t.Run("cancel waits for process exit", func(t *testing.T) {
		proc := newFakeManagedProc()
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		err := waitHeadlessEACSProcess(ctx, proc, t.TempDir(), 10*time.Millisecond, 5*time.Second, func() error {
			go func() {
				time.Sleep(40 * time.Millisecond)
				proc.finish()
			}()
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitHeadlessEACSProcess(cancel) = %v, want context.Canceled", err)
		}
		if !proc.waited.Load() {
			t.Fatal("returned from cancel branch before child process finished exiting")
		}
	})
}
