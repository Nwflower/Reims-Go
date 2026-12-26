package cpuperf

import (
	"testing"
	"time"
)

type step struct {
	after time.Duration
	vm    float64
	speed float64
	want  float64
}

func run(t *testing.T, steps []step) {
	t.Helper()
	clock := time.Unix(1000, 0)
	speed := 0.0
	m := &Monitor{now: func() time.Time { return clock }, read: func() (float64, bool) { return speed, speed > 0 }}
	for i, s := range steps {
		clock = clock.Add(s.after)
		speed = s.speed
		if got := m.Observe(s.vm); got != s.want {
			t.Fatalf("step %d: Observe(%v) at %v%% = %v, want %v", i, s.vm, s.speed, got, s.want)
		}
	}
}

const poll = 3 * time.Second

func TestLimitedAfterSustainedSlowSamples(t *testing.T) {
	run(t, []step{
		{poll, 38, 52, 0}, {poll, 38, 50, 0}, {poll, 38, 46, 0},
		{poll, 38, 49, 49},
		{poll, 38, 82, 82}, // between the thresholds the verdict holds
		{poll, 38, 140, 0},
		{poll, 38, 50, 0},
	})
}

func TestShortDipIsNotLimited(t *testing.T) {
	run(t, []step{
		{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
		{poll, 38, 80, 0},
		{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
	})
}

func TestIdleVMIsNoEvidence(t *testing.T) {
	run(t, []step{{poll, 3, 40, 0}, {poll, 3, 40, 0}, {poll, 3, 40, 0}, {poll, 3, 40, 0}, {poll, 3, 40, 0}})
}

func TestLongPauseRestartsCount(t *testing.T) {
	run(t, []step{
		{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
		{maxGap + time.Second, 38, 50, 0},
	})
}

func TestRapidCallsCountOnce(t *testing.T) {
	run(t, []step{
		{poll, 38, 50, 0}, {time.Millisecond, 38, 50, 0}, {time.Millisecond, 38, 50, 0},
		{time.Millisecond, 38, 50, 0}, {time.Millisecond, 38, 50, 0},
	})
}

func TestUnavailableCounterReportsNothing(t *testing.T) {
	run(t, []step{{poll, 38, 0, 0}, {poll, 38, 0, 0}, {poll, 38, 0, 0}, {poll, 38, 0, 0}, {poll, 38, 0, 0}})
}
