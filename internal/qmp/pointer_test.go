package qmp

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

type wheelRecorder struct {
	fakeExecutor
	times  []time.Time
	failAt int
}

func (q *wheelRecorder) Execute(cmd string, args any) error {
	q.times = append(q.times, time.Now())
	if len(q.times) == q.failAt {
		return errors.New("wheel command failed")
	}
	return q.fakeExecutor.Execute(cmd, args)
}

func TestMouseScrollCadence(t *testing.T) {
	for _, tc := range []struct {
		delta      int
		horizontal bool
		button     string
	}{
		{1, false, "wheel-down"}, {-120, false, "wheel-up"},
		{3, true, "wheel-right"}, {-2, true, "wheel-left"},
	} {
		t.Run(tc.button, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &wheelRecorder{}
				start := time.Now()
				if err := MouseScroll(t.Context(), q, tc.delta, tc.horizontal); err != nil {
					t.Fatal(err)
				}
				steps := max(tc.delta, -tc.delta)
				if len(q.calls) != steps {
					t.Fatalf("got %d reports for %d steps", len(q.calls), steps)
				}
				want := []any{mouseButtonEvent(tc.button, true), mouseButtonEvent(tc.button, false)}
				for i, call := range q.calls {
					if call["cmd"] != "input-send-event" || !reflect.DeepEqual(call["events"], want) {
						t.Fatalf("report %d: %v", i, call)
					}
					if got := q.times[i].Sub(start); got != time.Duration(i)*15*time.Millisecond {
						t.Fatalf("report %d at %v", i, got)
					}
				}
				if !time.Now().Equal(q.times[steps-1]) {
					t.Fatal("unnecessary wait after the last notch")
				}
			})
		})
	}
}

func TestMouseScrollStopsEarly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &wheelRecorder{}
		for _, delta := range []int{0, -121, 121} {
			if err := MouseScroll(t.Context(), q, delta, false); (err == nil) != (delta == 0) || len(q.times) != 0 {
				t.Fatalf("delta %d: %d commands, err=%v", delta, len(q.times), err)
			}
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
		defer cancel()
		err := MouseScroll(ctx, q, 120, false)
		if !errors.Is(err, context.DeadlineExceeded) || len(q.times) != 1 || time.Since(start) != 5*time.Millisecond {
			t.Fatalf("deadline: %d reports in %v, err=%v", len(q.times), time.Since(start), err)
		}
		q = &wheelRecorder{failAt: 2}
		if err := MouseScroll(t.Context(), q, 3, true); err == nil || len(q.times) != 2 {
			t.Fatalf("command failure: %d reports, err=%v", len(q.times), err)
		}
	})
}
