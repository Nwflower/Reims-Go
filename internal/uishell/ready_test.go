package uishell

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestHandshakeAfterListenerMount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Shell{ctx: t.Context()}
		p := s.beginPage()
		start := time.Now()
		var pings []time.Duration
		s.Emit = func(_ context.Context, name string, _ ...any) {
			if name != "reims:ui-ping" {
				t.Fatal(name)
			}
			elapsed := time.Since(start)
			pings = append(pings, elapsed)
			if elapsed >= 15*time.Millisecond {
				p.pong <- struct{}{}
			}
		}
		if err := s.handshake(t.Context(), p, nil); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed >= 60*time.Millisecond || len(pings) != 4 || pings[2] != 30*time.Millisecond || pings[3] != pings[2] {
			t.Fatalf("expected two round trips after mount, got %v", pings)
		}
	})
}

func TestHandshakeBackoffAndReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Shell{ctx: t.Context()}
		p := s.beginPage()
		want := []int64{0, 10, 30, 70, 150, 250, 350}
		start := time.Now()
		s.Emit = func(context.Context, string, ...any) {
			if elapsed := time.Since(start).Milliseconds(); elapsed != want[0] {
				t.Fatalf("ping at %d ms, want %d", elapsed, want[0])
			}
			want = want[1:]
			if len(want) == 0 {
				s.beginPage()
			}
		}
		if err := s.handshake(t.Context(), p, nil); err != nil || len(want) != 0 || p.ready.Load() {
			t.Fatalf("replacement failed: %v, remaining %v", err, want)
		}
	})
}
