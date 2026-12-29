// Package corehost serves the existing application to one authenticated
// desktop view at a time. Core owns the tray and application lifetime.
package corehost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uihost"
)

type handler func(bindings, json.RawMessage) (any, error)

func decode(raw json.RawMessage, args ...any) error {
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	if values == nil || len(values) != len(args) {
		return coreipc.ErrProtocol
	}
	for n, v := range values {
		if err := json.Unmarshal(v, args[n]); err != nil {
			return err
		}
	}
	return nil
}

// Bridge owns successive authenticated UI generations. AttachUI must install
// the supplied host into a fresh uihost.Connection session synchronously.
// D8-5 must expose App.ReattachUI independently of OnStartup for this wiring.
// Do not run application startup again or pre-attach a disconnected host.
type Bridge struct {
	RemoteUIHost
	AttachUI func(uihost.UIHost)
	// QuitCore signals the process owner after the departing view closes.
	// It is never called for tray detach, transport failure or UI replacement.
	QuitCore func()
}

type view struct {
	conn       *coreipc.Conn
	callbacks  context.Context
	assets     coreipc.AssetProxyServer
	hooks      app.Lifecycle
	getTasks   func() []app.Task
	done       chan struct{}
	wake       chan struct{}
	page       uint64                     // protected by RemoteUIHost.mu
	unresolved map[promptKey]*queuedEvent // ordered by RemoteUIHost.pending
	closing    sync.Mutex
	hidden     atomic.Bool
	quit       atomic.Bool
	ready      atomic.Bool
	attached   atomic.Bool
}

// Listen returns a private listener. The caller owns Accept, listener shutdown
// and distribution of token to the child over an inherited handle.
func (b *Bridge) Listen(token coreipc.Token, expected coreipc.Peer, a *app.App, hooks app.Lifecycle) (*coreipc.Listener, error) {
	return b.listen(token, expected, a, a.PluginAssetHandler(), hooks)
}

func (b *Bridge) listen(token coreipc.Token, expected coreipc.Peer, a bindings, assets http.Handler, hooks app.Lifecycle) (*coreipc.Listener, error) {
	if b.AttachUI == nil || hooks.DetachUI == nil || hooks.OnBeforeClose == nil {
		return nil, errors.New("corehost: missing desktop lifecycle")
	}
	expected.Role = "ui"
	cfg := coreipc.Config{Token: token, Role: "core", Expected: expected}
	cfg.Handle = func(ctx context.Context, c *coreipc.Conn, method string, raw json.RawMessage) (any, error) {
		if method == protocol.Connect {
			var challenge coreipc.Token
			if json.Unmarshal(raw, &challenge) != nil || challenge == (coreipc.Token{}) {
				return nil, coreipc.ErrAuth
			}
			return b.attach(ctx, c, assets, hooks, a.GetTasks, token, challenge)
		}
		v := b.active.Load()
		if v == nil || v.conn != c || !v.attached.Load() {
			return nil, uihost.ErrDetached
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch method {
		case protocol.Loading, protocol.Ready:
			var page uint64
			if json.Unmarshal(raw, &page) != nil || page == 0 {
				return nil, coreipc.ErrProtocol
			}
			return nil, b.pageChanged(v, page, method == protocol.Ready)
		case protocol.CloseRequested:
			return v.closeDecision(ctx), nil
		case protocol.FrontendEvent:
			var e protocol.Event
			if err := json.Unmarshal(raw, &e); err != nil {
				return nil, err
			}
			b.notify(e)
			return nil, nil
		}
		fn := dispatch[method]
		if fn == nil {
			return nil, coreipc.ErrMethodNotFound
		}
		return fn(a, raw)
	}
	return cfg.Listen()
}

func (b *Bridge) attach(ctx context.Context, c *coreipc.Conn, assets http.Handler, hooks app.Lifecycle, getTasks func() []app.Task, token, challenge coreipc.Token) ([]byte, error) {
	// The legacy App methods don't accept context. Retain only the authenticated
	// handler's callback-depth values. Each call supplies its own cancellation.
	v := &view{
		conn: c, callbacks: context.WithoutCancel(ctx), hooks: hooks, getTasks: getTasks,
		done: make(chan struct{}), wake: make(chan struct{}, 1),
	}
	ep, err := v.assets.Start(assets)
	if err != nil {
		return nil, err
	}
	reply, err := protocol.Seal(token, challenge, ep)
	if err != nil || !b.publish(v) {
		_ = v.assets.Close()
		if err == nil {
			err = coreipc.ErrBusy
		}
		return nil, err
	}
	b.AttachUI(&b.RemoteUIHost)
	v.attached.Store(true)
	go func() {
		b.deliver(v)
		v.hooks.DetachUI()
		_ = v.assets.Close()
		b.retire(v)
		close(v.done)
		if v.quit.Load() && b.QuitCore != nil {
			b.QuitCore()
		}
	}()
	return reply, nil
}

// DetachUI is an unconditional Core-initiated close. EOF also closes the
// window if the UI cannot acknowledge the request.
func (b *Bridge) DetachUI() {
	if v := b.active.Load(); v != nil {
		_ = v.conn.Close()
		<-v.done
	}
}

func (v *view) closeDecision(ctx context.Context) string {
	v.closing.Lock()
	defer v.closing.Unlock()
	if v.quit.Load() {
		return protocol.QuitCore
	}
	v.hidden.Store(false)
	if !v.hooks.OnBeforeClose(ctx) {
		v.quit.Store(true)
		return protocol.QuitCore
	}
	// The existing tray policy hides the window. A veto without WindowHide
	// is a pending confirmation, migration or other protected operation.
	if v.hidden.Load() {
		return protocol.Detach
	}
	return protocol.KeepOpen
}
