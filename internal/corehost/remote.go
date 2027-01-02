package corehost

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uihost"
)

var _ uihost.UIHost = (*RemoteUIHost)(nil)

type RemoteUIHost struct {
	active      atomic.Pointer[view]
	mu          sync.Mutex
	pending     []*queuedEvent
	taskResync  bool // guarded by mu
	dropped     atomic.Uint64
	subscribers map[*subscription]struct{}
}

// Disconnected is captured once by uihost.Attach, never looked up again on
// behalf of that session. A host without an authenticated view fails closed.
func (h *RemoteUIHost) Disconnected() <-chan struct{} {
	if v := h.active.Load(); v != nil {
		return v.conn.Closed()
	}
	done := make(chan struct{})
	close(done)
	return done
}

// Combine the caller's deadline and cancellation with the connection's
// handler values so coreipc reserves a reentrant worker on the UI side.
type callbackContext struct {
	context.Context
	values context.Context
}

func (c callbackContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.values.Value(key)
}

func (v *view) call(ctx context.Context, method string, param, result any) error {
	if v == nil {
		return uihost.ErrDetached
	}
	err := v.conn.Call(callbackContext{ctx, v.callbacks}, "ui/"+method, param, result)
	if errors.Is(err, coreipc.ErrClosed) {
		return uihost.ErrDetached
	}
	return err
}

func (h *RemoteUIHost) text(ctx context.Context, name string, param any) (string, error) {
	var value string
	err := h.active.Load().call(ctx, name, param, &value)
	return value, err
}

func (h *RemoteUIHost) OpenFileDialog(ctx context.Context, o uihost.OpenDialogOptions) (string, error) {
	return h.text(ctx, "OpenFileDialog", o)
}
func (h *RemoteUIHost) OpenDirectoryDialog(ctx context.Context, o uihost.OpenDialogOptions) (string, error) {
	return h.text(ctx, "OpenDirectoryDialog", o)
}
func (h *RemoteUIHost) SaveFileDialog(ctx context.Context, o uihost.SaveDialogOptions) (string, error) {
	return h.text(ctx, "SaveFileDialog", o)
}
func (h *RemoteUIHost) ClipboardGetText(ctx context.Context) (string, error) {
	return h.text(ctx, "ClipboardGetText", nil)
}
func (h *RemoteUIHost) ClipboardSetText(ctx context.Context, text string) error {
	return h.active.Load().call(ctx, "ClipboardSetText", text, nil)
}

func (h *RemoteUIHost) window(ctx context.Context, name string, param, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return h.active.Load().call(ctx, name, param, result)
}
func (h *RemoteUIHost) BrowserOpenURL(ctx context.Context, url string) {
	_ = h.window(ctx, "BrowserOpenURL", url, nil)
}
func (h *RemoteUIHost) WindowHide(ctx context.Context) {
	v := h.active.Load()
	if v != nil && ctx.Err() == nil {
		v.hidden.Store(true)
		// A managed view is being destroyed. Do not block the close policy
		// on a second RPC to a potentially unresponsive window.
		if v.onClosing != nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = v.call(ctx, "WindowHide", nil, nil)
	}
}

// FocusWindow pins both RPCs to one view and returns transport failures
// to the second instance waiting for a foreground acknowledgement.
func (h *RemoteUIHost) FocusWindow(ctx context.Context) error {
	v := h.active.Load()
	if v == nil || !v.attached.Load() {
		return uihost.ErrDetached
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := v.call(ctx, "WindowUnminimise", nil, nil); err != nil {
		return err
	}
	if err := v.call(ctx, "WindowShow", nil, nil); err != nil {
		return err
	}
	if !v.attached.Load() {
		return uihost.ErrDetached
	}
	return nil
}
func (h *RemoteUIHost) WindowShow(ctx context.Context) { _ = h.window(ctx, "WindowShow", nil, nil) }
func (h *RemoteUIHost) WindowUnminimise(ctx context.Context) {
	_ = h.window(ctx, "WindowUnminimise", nil, nil)
}
func (h *RemoteUIHost) WindowIsMinimised(ctx context.Context) bool {
	var minimized bool
	return h.window(ctx, "WindowIsMinimised", nil, &minimized) != nil || minimized
}
func (h *RemoteUIHost) WindowReloadApp(ctx context.Context) {
	_ = h.window(ctx, "WindowReloadApp", nil, nil)
}

func (h *RemoteUIHost) Quit(ctx context.Context) {
	v := h.active.Load()
	if v == nil {
		return
	}
	// The process owner handles managed exits, including the timeout.
	decision := v.closeDecision(ctx)
	if decision != protocol.KeepOpen && v.onClosing == nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := v.call(ctx, "Quit", decision, nil); err != nil {
			_ = v.conn.Close()
		}
	}
}
