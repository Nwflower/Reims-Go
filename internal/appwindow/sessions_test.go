package appwindow

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSessionsEnforcePluginLifetime(t *testing.T) {
	var sessions Sessions
	command, cancel := context.WithCancel(context.Background())
	defer cancel()
	var window context.Context
	finished := make(chan struct{})
	prepare := func(ctx context.Context) (func(), error) {
		window = ctx
		return func() {
			<-ctx.Done()
			close(finished)
		}, nil
	}
	if err := sessions.Start(command, prepare); err != nil {
		t.Fatal(err)
	}
	defer sessions.Close()
	cancel()
	if err := window.Err(); err != nil {
		t.Fatalf("command completion canceled the open window: %v", err)
	}
	if err := sessions.Start(context.Background(), prepare); !errors.Is(err, ErrWindowOpen) {
		t.Fatalf("opening a second window: %v", err)
	}
	sessions.Close()
	select {
	case <-finished:
	default:
		t.Fatal("scope closed before the viewer finished")
	}
	if err := sessions.Start(context.Background(), prepare); !errors.Is(err, ErrSessionsClosed) {
		t.Fatalf("opening a window after deactivation: %v", err)
	}
}

func TestSessionsCloseCancelsPendingStart(t *testing.T) {
	var sessions Sessions
	entered := make(chan struct{})
	errs := make(chan error, 1)
	go func() {
		errs <- sessions.Start(context.Background(), func(ctx context.Context) (func(), error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("preparation did not start")
	}
	sessions.Close()
	select {
	case err := <-errs:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startup after deactivation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("preparation did not stop")
	}
}
