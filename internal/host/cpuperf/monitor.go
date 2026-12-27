// Package cpuperf reports when the host CPU stays below its base speed while a
// VM keeps it busy, as laptop firmware power modes and small chargers cause.
package cpuperf

import (
	"sync"
	"time"
)

const (
	// An idle CPU clocks down by design, so only a busy VM is evidence.
	busyPercent = 20.0
	// Healthy CPUs run at or above 100% of base speed under load.
	limitedBelow  = 75.0
	recoveredFrom = 90.0
	// Consecutive slow samples needed before reporting.
	slowSamples = 4
	// Closer samples are too noisy to count.
	minInterval = time.Second
	// A VM not observed for longer than this is forgotten.
	maxGap = 15 * time.Second
)

// Process identifies one run of a VM. A restarted VM is a new Process.
type Process struct {
	PID       int
	CreatedAt time.Time
}

// streak is the evidence collected for one VM.
type streak struct {
	last    time.Time
	slow    int
	limited float64
}

// add counts one busy sample. Once limited, only recovery ends the streak.
func (s *streak) add(percent float64) {
	switch {
	case percent < limitedBelow:
		s.slow++
	case percent >= recoveredFrom || s.slow < slowSamples:
		s.slow = 0
	}
	s.limited = 0
	if s.slow >= slowSamples {
		s.limited = percent
	}
}

// Monitor turns CPU speed samples into a steady verdict per VM. VMs share only
// the counter reading, which is host-wide.
type Monitor struct {
	mu       sync.Mutex
	read     func() (float64, bool)
	now      func() time.Time
	lastRead time.Time
	percent  float64
	valid    bool
	vms      map[Process]*streak
}

// NewMonitor returns a monitor that reads the host's performance counter.
func NewMonitor() *Monitor {
	return &Monitor{read: newReader(), now: time.Now, vms: map[Process]*streak{}}
}

// Observe takes a VM's share of the host CPU in percent. It returns the CPU's
// speed as a percentage of its base speed while that speed is limited, else 0.
func (m *Monitor) Observe(vm Process, vmCPUPercent float64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for known, s := range m.vms {
		if now.Sub(s.last) > maxGap {
			delete(m.vms, known)
		}
	}
	s := m.vms[vm]
	if s == nil {
		s = &streak{}
		m.vms[vm] = s
	} else if now.Sub(s.last) < minInterval {
		return s.limited
	}
	s.last = now
	if m.lastRead.IsZero() || now.Sub(m.lastRead) >= minInterval {
		m.percent, m.valid = m.read()
		m.lastRead = now
	}
	if vmCPUPercent < busyPercent || !m.valid {
		s.slow, s.limited = 0, 0
		return 0
	}
	s.add(m.percent)
	return s.limited
}

var shared = sync.OnceValue(NewMonitor)

// Limited is Observe on the monitor that shares one counter between all VMs.
func Limited(vm Process, vmCPUPercent float64) float64 { return shared().Observe(vm, vmCPUPercent) }
