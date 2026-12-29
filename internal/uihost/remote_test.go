package uihost

import (
	"context"
	"errors"
	"testing"
	"time"
)

type remoteStub struct {
	UIHost
	disconnected, entered, release, off chan struct{}
	event                               func(...any)
}

func (r *remoteStub) Disconnected() <-chan struct{} { return r.disconnected }
func (r *remoteStub) EventsOn(_ context.Context, _ string, callback func(...any)) func() {
	r.event = callback
	return func() { close(r.off) }
}
func (r *remoteStub) ClipboardGetText(context.Context) (string, error) {
	close(r.entered)
	<-r.release
	return "late", nil
}

func TestRemoteInvalidationPrecedesCleanup(t *testing.T) {
	host := &remoteStub{disconnected: make(chan struct{}), entered: make(chan struct{}), release: make(chan struct{}), off: make(chan struct{})}
	defer close(host.release)
	revoked := make(chan struct{})
	session := Attach(t.Context(), host, func() { close(revoked) })
	session.EventsOn("event", func(...any) { t.Error("late callback") })
	result := make(chan error, 1)
	go func() { _, err := session.ClipboardGetText(); result <- err }()
	select {
	case <-host.entered:
	case <-time.After(time.Second):
		t.Fatal("clipboard did not start")
	}
	// Block both cleanup owners. No context cancellation or off callback can
	// possibly be responsible for rejecting these operations.
	session.mu.Lock()
	func() {
		defer session.mu.Unlock()
		close(host.disconnected)
		if session.IsAlive() || session.ctx.Err() != nil {
			t.Fatal("unexpected liveness")
		}
		host.event()
		select {
		case err := <-result:
			if !errors.Is(err, ErrDetached) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("request blocked on cleanup")
		}
	}()
	for _, done := range []chan struct{}{revoked, host.off} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("missing automatic cleanup")
		}
	}
}
