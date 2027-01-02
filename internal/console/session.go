package console

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

type bindingKey struct{}
type binding struct {
	instance string
	verify   func(context.Context) error
	identity func() error
	warn     func()
}

func (b binding) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.verify != nil {
		return b.verify(ctx)
	}
	return nil
}

// Bind checks the active instance after lock acquisition and again after
// dialing. An unbound idle socket can never satisfy a bound request.
func Bind(ctx context.Context, instance string, verify func() error) context.Context {
	return context.WithValue(ctx, bindingKey{}, binding{instance: instance, verify: func(context.Context) error { return verify() }})
}

// BindInput also retains a release-only identity check independent of
// authorization, for cancellation during a text stroke.
func BindInput(ctx context.Context, instance string, verify func(context.Context) error, identity func() error, warn func()) context.Context {
	return context.WithValue(ctx, bindingKey{}, binding{instance, verify, identity, warn})
}

type boundConn struct {
	qmpSession
	instance string
}
type batchKey struct{}

func reusable(ctx context.Context, conn qmpSession, b binding, created time.Time, life time.Duration) bool {
	if b.instance != "" {
		c, ok := conn.(*boundConn)
		if !ok || c.instance != b.instance {
			return false
		}
	}
	if ctx.Value(batchKey{}) != nil {
		deadline, _ := ctx.Deadline()
		return !deadline.After(created.Add(life))
	}
	return true
}

// Generation changes on explicit Forget and lifecycle operations, independent
// of the short idle connection reuse window.
func (m *Manager) Generation(dir string) uint64 {
	key, _ := lockKey(dir)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.generations[key]
}

// Session is valid only for the duration of WithSession's callback.
type Session struct {
	conn      qmpSession
	ctx       context.Context
	manager   *Manager
	dir       string
	pointer   bool
	releaseBy time.Time
}

type batchDeadline struct{}

// BatchContext starts the one host budget before decoding and resolving.
// Cancellation can shorten work but cannot consume the cleanup reserve.
func BatchContext(parent context.Context) (context.Context, context.CancelFunc) {
	if _, ok := parent.Value(batchDeadline{}).(time.Time); ok {
		return context.WithCancel(parent)
	}
	end := time.Now().Add(2 * time.Second)
	return context.WithDeadline(context.WithValue(parent, batchDeadline{}, end), end.Add(-200*time.Millisecond))
}

func (m *Manager) WithSession(ctx context.Context, dir string, fn func(*Session) error) error {
	if fn == nil {
		return errors.New("missing console operation")
	}
	// Reserve a final 200 ms for independent release-only compensation.
	ctx, cancel := BatchContext(ctx)
	releaseBy := ctx.Value(batchDeadline{}).(time.Time)
	defer cancel()
	ctx = context.WithValue(ctx, batchKey{}, true)
	return m.withCancelableConn(ctx, dir, func(conn qmpSession) error {
		// A callback may already have published a prefix. Never replay it.
		conn.(*trackingSession).replayUnsafe = true
		s := &Session{conn: conn, ctx: ctx, manager: m, dir: dir, releaseBy: releaseBy}
		if err := fn(s); err != nil {
			return err
		}
		return ctx.Err()
	})
}
func (s *Session) Context() context.Context { return s.ctx }
func (s *Session) Execute(cmd string, args any) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.conn.Execute(cmd, args)
}
func (s *Session) Screendump(path string) (string, error) {
	if err := s.ctx.Err(); err != nil {
		return "", err
	}
	return s.conn.Screendump(path)
}
func (s *Session) PointerAvailable() error {
	if s.pointer {
		return nil
	}
	mice, err := qmp.QueryMice(s.conn)
	if err != nil {
		return err
	}
	if !qmp.HasCurrentAbsoluteMouse(mice) {
		return errors.New("VM has no active absolute pointer")
	}
	s.pointer = true
	return nil
}

// Release is the only recovery operation. Keep both locks, discard the
// potentially desynchronized stream, and recheck identity on both sides
// of a fresh dial before sending a single release-only report.
func (s *Session) Release(ctx context.Context, keys, buttons []string, verify func() error) error {
	_ = s.conn.Close()
	fy, isFyRun := fyRunConn(s.conn)
	if isFyRun {
		fy.identity = verify
	}
	if !s.releaseBy.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, s.releaseBy)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	if isFyRun {
		// A new RPC connection is opened for each transition. Retain the
		// original endpoint and pointer coordinates across recovery.
		return qmp.ReleaseInputs(fy.recovery(ctx), keys, buttons)
	}
	conn, err := s.manager.dialSession(ctx, s.dir)
	if err != nil {
		return err
	}
	if _, changed := conn.(*fyRunSession); changed {
		return errors.New("console transport changed during release")
	}
	_, _, err = runSession(ctx, conn, true, false, func(c qmpSession) error {
		if err := verify(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return qmp.ReleaseInputs(c, keys, buttons)
	})
	return err
}

func (m *Manager) pressCombo(ctx context.Context, dir, key string, mods []string) error {
	if b, _ := ctx.Value(bindingKey{}).(binding); b.identity != nil {
		return m.boundInput(ctx, dir, b, false, func(send func(string, bool) error) error {
			return qmp.PressComboWithSender(ctx, 25*time.Millisecond, key, mods, send)
		})
	}
	return m.withConn(ctx, dir, func(conn qmpSession) error { return qmp.PressCombo(ctx, conn, 25*time.Millisecond, key, mods...) })
}

func (m *Manager) typeBound(ctx context.Context, dir string, strokes []qmp.Stroke, progress func(int, int), b binding) (int, error) {
	done := 0
	err := m.boundInput(ctx, dir, b, false, func(send func(string, bool) error) error {
		return qmp.TypeStrokesWithSender(ctx, strokes, 20*time.Millisecond, 15*time.Millisecond, func(n int) {
			done = n
			if progress != nil {
				progress(n, len(strokes))
			}
		}, send)
	})
	return done, err
}

func (m *Manager) boundInput(ctx context.Context, dir string, b binding, mouse bool, run func(func(string, bool) error) error) error {
	return m.withCancelableConn(ctx, dir, func(c qmpSession) (err error) {
		c.(*trackingSession).replayUnsafe = true
		held := map[string]bool{}
		defer func() {
			if len(held) == 0 {
				return
			}
			keys, buttons := slices.Sorted(maps.Keys(held)), []string(nil)
			if mouse {
				buttons, keys = keys, nil
			}
			recovery, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
			defer cancel()
			s := Session{conn: c, manager: m, dir: dir}
			if releaseErr := s.Release(recovery, keys, buttons, b.identity); releaseErr != nil {
				err = errors.Join(err, errors.New("release_unconfirmed"), releaseErr)
				if b.warn != nil {
					b.warn()
				}
			}
		}()
		send := qmp.SendKey
		fy, isFyRun := fyRunConn(c)
		if mouse {
			send = qmp.MouseButton
		}
		err = run(func(k string, down bool) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if down {
				if err := b.check(ctx); err != nil {
					return err
				}
				if isFyRun && !mouse {
					// A rejected local code was never put on the wire.
					if _, err := fy.client.HIDUsage(k); err != nil {
						return err
					}
				}
				held[k] = true
			}
			if err := send(c, k, down); err != nil {
				return err
			}
			if !down {
				delete(held, k)
			}
			return nil
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	})
}
