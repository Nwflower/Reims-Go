package corehost

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/uihost"
)

func TestRendererReadinessAcrossReload(t *testing.T) {
	f := setup(t)
	pings := make(chan struct{}, 16)
	f.native.probe = func() { pings <- struct{}{} }
	ctx := t.Context()
	f.EventsEmit(ctx, "reims:runtime-warning", "startup")
	f.connect(t, &f.testApp, nil, nil)
	for _, phase := range []string{"startup", "reload"} {
		if phase == "reload" {
			f.WindowReloadApp(ctx)
			// Arrive between native navigation and the next OnDomReady.
			f.EventsEmit(ctx, "reims:runtime-warning", phase)
		}
		done := make(chan error, 1)
		go func() { done <- f.ui.Ready(ctx) }()
		take(t, pings)
		f.EventsEmit(ctx, "reims:tray-select-vm", phase)
		f.EventsEmit(ctx, "reims:confirm-request", phase)
		f.native.listeners["reims:ui-pong"]()
		take(t, pings)
		select {
		case e := <-f.native.events:
			t.Fatal("delivered before second probe", e)
		case err := <-done:
			t.Fatal("premature readiness", err)
		default:
		}
		f.native.listeners["reims:ui-pong"]()
		if err := take(t, done); err != nil {
			t.Fatal(err)
		}
		var got []string
		for range 4 {
			e := take(t, f.native.events)
			if e.Name == protocol.StateChanged {
				continue
			}
			if len(e.Args) != 1 || e.Args[0] != phase {
				t.Fatal(e)
			}
			got = append(got, e.Name)
		}
		if fmt.Sprint(got) != "[reims:runtime-warning reims:tray-select-vm reims:confirm-request]" {
			t.Fatal(got)
		}
		f.EventsEmit(ctx, confirmResolved, phase)
		if e := take(t, f.native.events); e.Name != confirmResolved {
			t.Fatal(e)
		}
	}
	if f.DroppedEvents() != 0 {
		t.Fatal("lost events")
	}
}

func TestOverflowResync(t *testing.T) {
	f := setup(t)
	f.connect(t, &f.testApp, nil, nil)
	for i := range maxPendingEvents + 3 {
		f.EventsEmit(t.Context(), "reims:runtime-warning", i)
	}
	if f.DroppedEvents() != 3 {
		t.Fatal("wrong loss count", f.DroppedEvents())
	}
	f.ready(t)
	next := 0
	for range maxPendingEvents + 1 {
		e := take(t, f.native.events)
		if e.Name == protocol.StateChanged {
			continue
		}
		if e.Args[0] != float64(next) {
			t.Fatal("queue order", e)
		}
		next++
	}
	if next != maxPendingEvents {
		t.Fatal("missing state resync")
	}
}

func TestBridgeReplacement(t *testing.T) {
	f := setup(t)
	f.connect(t, &f.testApp, nil, nil)
	old := f.connection.Current()
	stale := old.PromptID("confirm", 1)
	f.EventsEmit(t.Context(), "reims:confirm-request", stale)
	f.EventsEmit(t.Context(), "reims:tray-select-vm", "before")
	f.DetachUI()
	take(t, f.revoked)
	f.EventsEmit(t.Context(), "reims:tray-select-vm", "between")
	f.ui, f.native = shell()
	f.revoked = make(chan struct{})
	f.connect(t, &f.testApp, nil, nil)
	current := f.connection.Current()
	if old.IsAlive() || !current.IsAlive() || current.Generation() == old.Generation() {
		t.Fatal("generation was reused")
	}
	if !errors.Is(f.connection.Reply(stale, nil), uihost.ErrDetached) {
		t.Fatal("stale grant")
	}
	f.ready(t)
	var got []any
	for range 3 {
		e := take(t, f.native.events)
		if e.Name == protocol.StateChanged {
			continue
		}
		if e.Name != "reims:tray-select-vm" {
			t.Fatal("stale prompt replay", e)
		}
		got = append(got, e.Args[0])
	}
	if fmt.Sprint(got) != "[before between]" {
		t.Fatal(got)
	}
	if err := f.connection.Reply(current.PromptID("confirm", 2), nil); err != nil {
		t.Fatal(err)
	}
}

func TestImmediateRevocation(t *testing.T) {
	for _, mode := range []string{"EOF", "Close"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			hold := make(chan struct{})
			defer close(hold)
			f.AttachUI = func(h uihost.UIHost) {
				f.connection.Replace(t.Context(), h, func() { <-hold; close(f.revoked) })
			}
			started := make(chan struct{})
			f.native.open = func(ctx context.Context, _ uihost.OpenDialogOptions) (string, error) {
				close(started)
				<-ctx.Done()
				return "late", nil
			}
			f.connect(t, &f.testApp, nil, nil)
			f.ready(t)
			conn := f.active.Load().conn
			session := f.connection.Current()
			results := make(chan error, 3)
			replies := make(chan error, 2)
			go func() { _, err := session.OpenFileDialog(uihost.OpenDialogOptions{}); results <- err }()
			take(t, started)
			var approved atomic.Bool
			ids := []string{session.PromptID("confirm", 1), session.PromptID("elevate", 2)}
			for i, id := range ids {
				reply := make(chan struct{}, 1)
				go func() {
					select {
					case <-session.Done():
						results <- uihost.ErrDetached
					case <-reply:
						results <- f.connection.Commit(session.Generation(), func() { approved.Store(true) })
					}
				}()
				name := []string{"reims:confirm-request", "reims:elevate-request"}[i]
				f.EventsEmit(t.Context(), name, id)
				for take(t, f.native.events).Name != name {
				}
				go func() {
					<-conn.Closed()
					replies <- f.connection.Reply(id, func() { reply <- struct{}{} })
				}()
			}
			if mode == "EOF" {
				f.ui.Close()
			} else {
				_ = conn.Close()
			}
			take(t, conn.Closed())
			if session.IsAlive() {
				t.Fatal("transport closed, session still alive")
			}
			for _, id := range ids {
				if err := f.connection.Reply(id, func() { approved.Store(true) }); !errors.Is(err, uihost.ErrDetached) {
					t.Fatal(err)
				}
			}
			if err := f.connection.Commit(session.Generation(), func() { approved.Store(true) }); !errors.Is(err, uihost.ErrDetached) {
				t.Fatal(err)
			}
			for range 3 {
				if err := take(t, results); !errors.Is(err, uihost.ErrDetached) {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := take(t, replies); !errors.Is(err, uihost.ErrDetached) {
					t.Fatal("late approval", err)
				}
			}
			if approved.Load() {
				t.Fatal("late approval committed")
			}
			select {
			case <-f.revoked:
				t.Fatal("cleanup not blocked")
			default:
			}
		})
	}
}
