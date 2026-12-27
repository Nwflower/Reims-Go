package cpuperf

import (
	"testing"
	"time"
)

var (
	vmA = Process{PID: 1, CreatedAt: time.Unix(100, 0)}
	vmB = Process{PID: 2, CreatedAt: time.Unix(200, 0)}
)

// step is one observation. A speed of 0 is a failed reading.
type step struct {
	after time.Duration
	vm    float64
	speed float64
	want  float64
}

type vmStep struct {
	proc Process
	step
}

func run(t *testing.T, steps []step) {
	t.Helper()
	vmSteps := make([]vmStep, 0, len(steps))
	for _, s := range steps {
		vmSteps = append(vmSteps, vmStep{vmA, s})
	}
	runVMs(t, vmSteps)
}

func runVMs(t *testing.T, steps []vmStep) *Monitor {
	t.Helper()
	clock := time.Unix(1000, 0)
	speed := 0.0
	m := &Monitor{
		now:  func() time.Time { return clock },
		read: func() (float64, bool) { return speed, speed > 0 },
		vms:  map[Process]*streak{},
	}
	for i, s := range steps {
		clock = clock.Add(s.after)
		speed = s.speed
		if got := m.Observe(s.proc, s.vm); got != s.want {
			t.Fatalf("step %d: PID %d Observe(%v) at %v%% = %v, want %v", i, s.proc.PID, s.vm, s.speed, got, s.want)
		}
	}
	return m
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

func TestInterruptedStreakStartsOver(t *testing.T) {
	for name, interruption := range map[string]step{
		"idle VM":        {poll, 3, 50, 0},
		"failed reading": {poll, 38, 0, 0},
		"recovered CPU":  {poll, 38, 140, 0},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, []step{
				{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
				interruption,
				{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
				{poll, 38, 50, 50},
				interruption, // also clears a warning that is already shown
				{poll, 38, 50, 0}, {poll, 38, 50, 0}, {poll, 38, 50, 0},
				{poll, 38, 50, 50},
			})
		})
	}
}

func TestSlowSamplesDoNotCountForAnotherVM(t *testing.T) {
	runVMs(t, []vmStep{
		{vmA, step{poll, 38, 50, 0}}, {vmA, step{poll, 38, 50, 0}}, {vmA, step{poll, 38, 50, 0}},
		{vmB, step{poll, 38, 50, 0}},
		{vmA, step{poll, 38, 50, 50}},
		{vmB, step{poll, 38, 50, 0}}, {vmB, step{poll, 38, 50, 0}}, {vmB, step{poll, 38, 50, 50}},
	})
}

func TestIdleVMDoesNotHoldBackBusyVM(t *testing.T) {
	const soon = 200 * time.Millisecond // both VMs use the same reading
	var steps []vmStep
	for _, want := range []float64{0, 0, 0, 50, 50} {
		steps = append(steps, vmStep{vmB, step{poll, 3, 50, 0}}, vmStep{vmA, step{soon, 38, 50, want}})
	}
	runVMs(t, steps)
}

func TestRestartedVMStartsOver(t *testing.T) {
	restarted := Process{PID: vmA.PID, CreatedAt: vmA.CreatedAt.Add(time.Hour)}
	m := runVMs(t, []vmStep{
		{vmA, step{poll, 38, 50, 0}}, {vmA, step{poll, 38, 50, 0}}, {vmA, step{poll, 38, 50, 0}},
		{vmA, step{poll, 38, 50, 50}},
		{restarted, step{poll, 38, 50, 0}},
		{restarted, step{maxGap, 38, 50, 0}},
	})
	if len(m.vms) != 1 {
		t.Fatalf("monitor keeps %d VMs, want only the running one", len(m.vms))
	}
}
