package console

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type blockedInput struct {
	fakeQMPSession
	closedCh chan struct{}
	once     sync.Once
	cancel   context.CancelFunc
}

func (b *blockedInput) Execute(string, any) error {
	b.cancel()
	<-b.closedCh
	return errors.New("lost reply")
}
func (b *blockedInput) Close() error { b.once.Do(func() { close(b.closedCh) }); return nil }

type releaseRecorder struct {
	fakeQMPSession
	data string
}

func (r *releaseRecorder) Execute(_ string, args any) error {
	b, _ := json.Marshal(args)
	r.data = string(b)
	return nil
}

func TestBoundCompositeLostDown(t *testing.T) {
	for _, op := range []string{"press", "click", "paste"} {
		t.Run(op, func(t *testing.T) {
			m := NewManager()
			defer m.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			block := &blockedInput{closedCh: make(chan struct{}), cancel: cancel}
			defer block.Close()
			recovery := &releaseRecorder{}
			dials := 0
			m.dial = func(c context.Context, _ string) (qmpSession, error) {
				dials++
				if dials == 1 {
					return block, nil
				}
				if _, ok := c.Deadline(); !ok || c.Err() != nil {
					return nil, errors.New("unbounded recovery")
				}
				return recovery, nil
			}
			checks, warnings := 0, 0
			ctx = BindInput(ctx, "guest", func(context.Context) error { return nil }, func() error { checks++; return nil }, func() { warnings++ })
			dir := t.TempDir()
			done := make(chan error, 1)
			go func() {
				switch op {
				case "press":
					done <- m.PressKey(ctx, dir, "b", "ctrl")
				case "click":
					done <- m.MouseClick(ctx, dir, "left")
				case "paste":
					done <- m.SendPasteShortcutCombo(ctx, dir, "ctrl+shift+v")
				}
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked QMP write")
			}
			want := "ctrl"
			if op == "click" {
				want = "left"
			}
			if dials != 2 || warnings != 0 || checks != 2 || !strings.Contains(recovery.data, want) || !strings.Contains(recovery.data, `"down":false`) || strings.Contains(recovery.data, `"down":true`) {
				t.Fatal(dials, warnings, checks, recovery.data)
			}
		})
	}
}

func TestBatchReusesEntryDeadline(t *testing.T) {
	m := NewManager()
	defer m.Close()
	ctx, cancel := BatchContext(t.Context())
	defer cancel()
	end := ctx.Value(batchDeadline{}).(time.Time)
	m.dial = func(context.Context, string) (qmpSession, error) { return &fakeQMPSession{}, nil }
	err := m.WithSession(ctx, t.TempDir(), func(s *Session) error {
		work, _ := s.Context().Deadline()
		if s.releaseBy != end || end.Sub(work) != 200*time.Millisecond {
			t.Fatal("budget reset")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type lostFinalShift struct {
	fakeQMPSession
	calls int
	lost  error
	last  string
}

func (f *lostFinalShift) Execute(_ string, args any) error {
	f.calls++
	if f.calls == 4 {
		raw, _ := json.Marshal(args)
		f.last = string(raw)
		return f.lost
	}
	return nil
}

func TestBoundFinalShiftReleaseFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m := NewManager()
		defer m.Close()
		dir := t.TempDir()
		original := &lostFinalShift{lost: errors.New("lost final shift")}
		recovery := &releaseRecorder{}
		lostRecovery := errors.New("recovery dial failed")
		dials, warnings := 0, 0
		m.dial = func(context.Context, string) (qmpSession, error) {
			dials++
			switch dials {
			case 1:
				return original, nil
			case 2:
				if !original.closed.Load() {
					t.Fatal("original connection still open")
				}
				if fail {
					return nil, lostRecovery
				}
				return recovery, nil
			default:
				return &fakeQMPSession{}, nil
			}
		}
		ctx := BindInput(t.Context(), "guest", func(context.Context) error { return nil }, func() error { return nil }, func() { warnings++ })
		_, err := m.TypeText(ctx, dir, "A", nil)
		if !errors.Is(err, original.lost) || !strings.Contains(original.last, "shift") || !strings.Contains(original.last, `"down":false`) || errors.Is(err, lostRecovery) != fail || strings.Contains(err.Error(), "release_unconfirmed") != fail {
			t.Fatal(original.last, err)
		}
		if fail && warnings != 1 || !fail && (warnings != 0 || !strings.Contains(recovery.data, "shift") || !strings.Contains(recovery.data, `"down":false`)) {
			t.Fatal(warnings, recovery.data)
		}
		if err := m.PressKey(ctx, dir, "b"); err != nil || dials != 3 || original.calls != 4 {
			t.Fatal("reused original connection", dials, original.calls, err)
		}
	}
}
func TestClosedSessionNeverReturnedToCache(t *testing.T) {
	conn := &fakeQMPSession{}
	_, keep, err := runSession(t.Context(), conn, true, true, func(c qmpSession) error { return c.Close() })
	if keep || err != nil || !conn.closed.Load() {
		t.Fatal(keep, err)
	}
}
