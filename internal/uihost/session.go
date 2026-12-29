package uihost

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

var ErrDetached = errors.New("desktop UI detached")
var nextGeneration atomic.Uint64

// Session belongs to a single UI connection. Its generation never changes.
type Session struct {
	health        health
	ctx           context.Context
	remoteDone    <-chan struct{}
	host          UIHost
	gen           uint64
	mu            sync.Mutex
	cancel        context.CancelFunc
	onDisconnect  func()
	drain         sync.WaitGroup
	subscriptions map[*subscription]struct{}
}

type subscription struct{ stop func() }

func Attach(parent context.Context, host UIHost, onDisconnect func()) *Session {
	ctx, cancel := context.WithCancel(parent)
	s := &Session{
		ctx: ctx, host: host, gen: nextGeneration.Add(1),
		cancel: cancel, onDisconnect: onDisconnect, subscriptions: make(map[*subscription]struct{}),
	}
	// One reference for detach itself, plus one per subscription from
	// admission until its host unsubscribe callback finishes.
	s.drain.Add(1)
	if remote, ok := host.(interface{ Disconnected() <-chan struct{} }); ok {
		// Pin this generation's transport even if the host later reconnects.
		s.remoteDone = remote.Disconnected()
	}
	context.AfterFunc(ctx, s.DetachUI)
	if s.remoteDone != nil {
		go func() {
			select {
			case <-s.remoteDone:
				s.DetachUI()
			case <-ctx.Done():
			}
		}()
	}
	return s
}

func (s *Session) DetachUI() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cancel == nil {
		s.mu.Unlock()
		return // The cleanup owner may be calling us from a host callback.
	}
	s.cancel()
	s.cancel = nil
	s.mu.Unlock()
	defer s.drain.Done()

	// Revoke authority before any potentially blocking external unsubscribe.
	if s.onDisconnect != nil {
		s.onDisconnect()
	}
	s.mu.Lock()
	subs := s.subscriptions
	s.subscriptions = nil
	s.mu.Unlock()
	for sub := range subs {
		sub.stop()
	}
}

func (s *Session) IsAlive() bool {
	if s == nil || s.host == nil || s.ctx.Err() != nil {
		return false
	}
	// Commit and Reply cannot depend on scheduling of the cleanup goroutine.
	select {
	case <-s.remoteDone:
		return false
	default:
		return true
	}
}
func (s *Session) Generation() uint64 {
	if s == nil {
		return 0
	}
	return s.gen
}
func (s *Session) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.ctx.Done()
}

// Native dialogs may ignore context cancellation. Release the caller on
// disconnect and discard late selections, even if the native call outlives us.
func (s *Session) request(call func(context.Context, UIHost) (string, error)) (string, error) {
	if !s.IsAlive() {
		return "", ErrDetached
	}
	type result struct {
		value string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		if s.IsAlive() {
			value, err := call(s.ctx, s.host)
			done <- result{value, err}
		}
	}()
	select {
	case r := <-done:
		if s.IsAlive() {
			return r.value, r.err
		}
	case <-s.ctx.Done():
	case <-s.remoteDone:
	}
	return "", ErrDetached
}

func (s *Session) OpenFileDialog(opts OpenDialogOptions) (string, error) {
	return s.request(func(ctx context.Context, h UIHost) (string, error) {
		return h.OpenFileDialog(ctx, opts)
	})
}

func (s *Session) OpenDirectoryDialog(opts OpenDialogOptions) (string, error) {
	return s.request(func(ctx context.Context, h UIHost) (string, error) {
		return h.OpenDirectoryDialog(ctx, opts)
	})
}

func (s *Session) SaveFileDialog(opts SaveDialogOptions) (string, error) {
	return s.request(func(ctx context.Context, h UIHost) (string, error) {
		return h.SaveFileDialog(ctx, opts)
	})
}

func (s *Session) ClipboardGetText() (string, error) {
	return s.request(func(ctx context.Context, h UIHost) (string, error) {
		return h.ClipboardGetText(ctx)
	})
}

func (s *Session) ClipboardSetText(text string) error {
	_, err := s.request(func(ctx context.Context, h UIHost) (string, error) {
		return "", h.ClipboardSetText(ctx, text)
	})
	return err
}

func (s *Session) BrowserOpenURL(url string) error {
	if !s.IsAlive() {
		return ErrDetached
	}
	s.host.BrowserOpenURL(s.ctx, url)
	return nil
}

func (s *Session) EventsOn(name string, callback func(...any)) func() {
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	if !s.IsAlive() {
		s.mu.Unlock()
		return func() {}
	}
	s.drain.Add(1)
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(s.ctx)
	off := s.host.EventsOn(ctx, name, func(data ...any) {
		if ctx.Err() == nil && s.IsAlive() {
			callback(data...)
		}
	})
	sub := &subscription{stop: func() {
		defer s.drain.Done()
		cancel()
		if off != nil {
			off()
		}
	}}
	s.mu.Lock()
	if s.subscriptions == nil {
		// EventsOn can synchronously detach before it returns off.
		s.mu.Unlock()
		sub.stop()
		return func() {}
	}
	s.subscriptions[sub] = struct{}{}
	s.mu.Unlock()
	return func() {
		// Removing the entry transfers sole ownership of off to this
		// caller. Detach takes ownership of all remaining entries.
		s.mu.Lock()
		_, owned := s.subscriptions[sub]
		delete(s.subscriptions, sub)
		s.mu.Unlock()
		if owned {
			sub.stop()
		}
	}
}

func (s *Session) EventsEmit(name string, data ...any) bool {
	if !s.IsAlive() {
		return false
	}
	s.host.EventsEmit(s.ctx, name, data...)
	return true
}

func (s *Session) WindowHide() {
	if s.IsAlive() {
		s.host.WindowHide(s.ctx)
	}
}

func (s *Session) WindowShow() error {
	if !s.IsAlive() {
		return ErrDetached
	}
	if remote, ok := s.host.(interface{ FocusWindow(context.Context) error }); ok {
		if err := remote.FocusWindow(s.ctx); err != nil {
			return err
		}
	} else {
		s.host.WindowUnminimise(s.ctx)
		s.host.WindowShow(s.ctx)
	}
	if !s.IsAlive() {
		return ErrDetached
	}
	return nil
}

func (s *Session) WindowIsMinimised() bool {
	return !s.IsAlive() || s.host.WindowIsMinimised(s.ctx)
}

func (s *Session) WindowReloadApp() {
	if s.IsAlive() {
		s.host.WindowReloadApp(s.ctx)
	}
}

func (s *Session) Quit() error {
	if !s.IsAlive() {
		return ErrDetached
	}
	s.host.Quit(s.ctx)
	return nil
}
