package uishell

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/uihost"
)

type page struct {
	id       uint64
	pong     chan struct{}
	replaced chan struct{}
	ready    atomic.Bool
}

type reloadHost struct {
	uihost.UIHost
	shell *Shell
}

func (h reloadHost) WindowReloadApp(ctx context.Context) {
	// Stop accepting deliveries before the native navigation begins. The
	// ensuing OnDomReady starts a new probe, including for watchdog reloads.
	h.shell.beginPage()
	h.UIHost.WindowReloadApp(ctx)
}

func (s *Shell) beginPage() *page {
	p := &page{id: 1, pong: make(chan struct{}, 1), replaced: make(chan struct{})}
	for {
		old := s.page.Load()
		if old != nil {
			p.id = old.id + 1
		}
		if s.page.CompareAndSwap(old, p) {
			if old != nil {
				close(old.replaced)
			}
			return p
		}
	}
}

// Ready starts the same renderer handshake as a new OnDomReady callback.
func (s *Shell) Ready(ctx context.Context) error {
	return s.probe(ctx, s.beginPage())
}

func (s *Shell) probe(ctx context.Context, p *page) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.conn.Closed():
		return uihost.ErrDetached
	case <-p.replaced:
		return nil
	case <-s.startup:
	}
	if err := s.conn.Call(ctx, protocol.Loading, p.id, nil); err != nil {
		return err
	}
	if err := s.handshake(ctx, p, s.conn.Closed()); err != nil || s.page.Load() != p {
		return err
	}
	p.ready.Store(true)
	return s.conn.Call(ctx, protocol.Ready, p.id, nil)
}

func (s *Shell) handshake(ctx context.Context, p *page, closed <-chan struct{}) error {
	// useHostStreams emits one unsolicited pong before installing its listeners.
	// Require another round trip to the renderer after that first signal.
	delay := 10 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for round := 0; round < 2; {
		select {
		case <-p.pong:
		default:
		}
		s.Emit(s.ctx, "reims:ui-ping", time.Now().UnixMilli())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closed:
			return uihost.ErrDetached
		case <-p.replaced:
			return nil
		case <-timer.C:
			delay = min(2*delay, 100*time.Millisecond)
			timer.Reset(delay)
		case <-p.pong:
			round++
		}
	}
	return nil
}
