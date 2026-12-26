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
	// A longer pause between busy samples starts the count again.
	maxGap = 15 * time.Second
)

// Monitor turns CPU speed samples into a steady verdict.
type Monitor struct {
	mu       sync.Mutex
	read     func() (float64, bool)
	now      func() time.Time
	lastRead time.Time
	lastBusy time.Time
	percent  float64
	valid    bool
	slow     int
	limited  bool
}

// NewMonitor returns a monitor that reads the host's performance counter.
func NewMonitor() *Monitor {
	return &Monitor{read: newReader(), now: time.Now}
}

// Observe takes a VM's share of the host CPU in percent. It returns the CPU's
// speed as a percentage of its base speed while that speed is limited, else 0.
func (m *Monitor) Observe(vmCPUPercent float64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	fresh := m.lastRead.IsZero() || now.Sub(m.lastRead) >= minInterval
	if fresh {
		m.percent, m.valid = m.read()
		m.lastRead = now
	}
	if vmCPUPercent < busyPercent || !m.valid {
		return 0
	}
	if !m.lastBusy.IsZero() && now.Sub(m.lastBusy) > maxGap {
		m.slow, m.limited = 0, false
	}
	m.lastBusy = now
	if fresh {
		m.count()
	}
	if !m.limited {
		return 0
	}
	return m.percent
}

func (m *Monitor) count() {
	switch {
	case m.percent < limitedBelow:
		m.slow++
		m.limited = m.limited || m.slow >= slowSamples
	case m.percent >= recoveredFrom:
		m.slow, m.limited = 0, false
	case !m.limited:
		m.slow = 0
	}
}

var shared = sync.OnceValue(NewMonitor)

// Limited is Observe on the monitor shared by every VM on this host.
func Limited(vmCPUPercent float64) float64 { return shared().Observe(vmCPUPercent) }
