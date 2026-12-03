package host

import (
	"sync"
	"sync/atomic"
	"time"
)

// DefaultTakeoverMoveThresholdPx is the minimum cursor displacement inside a
// VM window client area before pure mouse movement triggers user takeover.
// Keyboard presses, mouse clicks, and scroll wheel events trigger immediately.
const DefaultTakeoverMoveThresholdPx = 24

type moveAnchor struct {
	vmKey string
	x, y  int32
	at    time.Time
}

// TakeoverMonitor watches physical host keyboard and mouse activity over
// targeted VM windows and notifies onTakeover within milliseconds so Agent
// input yields immediately to the user.
type TakeoverMonitor struct {
	onTakeover func(vmKey, reason string)
	threshold  int32

	targets atomic.Pointer[map[uint32]string]

	anchorMu sync.Mutex
	anchor   moveAnchor

	mu       sync.Mutex
	started  bool
	closed   bool
	stopHook func()
}

// NewTakeoverMonitor creates a takeover monitor. Platform hooks start lazily
// when SetTargets receives at least one PID.
func NewTakeoverMonitor(onTakeover func(vmKey, reason string)) *TakeoverMonitor {
	return &TakeoverMonitor{
		onTakeover: onTakeover,
		threshold:  DefaultTakeoverMoveThresholdPx,
	}
}

// SetTargets replaces the set of monitored VM PID -> vmKey mappings.
func (m *TakeoverMonitor) SetTargets(pidToVM map[uint32]string) {
	if m == nil {
		return
	}
	cp := make(map[uint32]string, len(pidToVM))
	for pid, key := range pidToVM {
		if pid > 0 && key != "" {
			cp[pid] = key
		}
	}
	m.targets.Store(&cp)

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if len(cp) == 0 {
		if m.started && m.stopHook != nil {
			stop := m.stopHook
			m.stopHook = nil
			m.started = false
			m.mu.Unlock()
			stop()
			m.mu.Lock()
		}
		return
	}
	if !m.started {
		m.started = true
		m.stopHook = m.startPlatformHooks()
	}
}

// Close tears down any active platform hooks.
func (m *TakeoverMonitor) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	stop := m.stopHook
	m.stopHook = nil
	m.started = false
	m.mu.Unlock()
	empty := map[uint32]string{}
	m.targets.Store(&empty)
	if stop != nil {
		stop()
	}
}

func (m *TakeoverMonitor) emit(vmKey, reason string) {
	if m == nil || vmKey == "" || m.onTakeover == nil {
		return
	}
	go m.onTakeover(vmKey, reason)
}

// evalMouseMove updates the per-VM cursor anchor and returns true once pointer
// displacement inside the VM client area reaches or exceeds the anti-jitter threshold.
func (m *TakeoverMonitor) evalMouseMove(vmKey string, x, y int32, now time.Time) bool {
	if vmKey == "" {
		m.anchorMu.Lock()
		m.anchor = moveAnchor{}
		m.anchorMu.Unlock()
		return false
	}
	threshold := m.threshold
	if threshold <= 0 {
		threshold = DefaultTakeoverMoveThresholdPx
	}
	m.anchorMu.Lock()
	defer m.anchorMu.Unlock()
	if m.anchor.vmKey != vmKey || now.Sub(m.anchor.at) > 750*time.Millisecond {
		m.anchor = moveAnchor{vmKey: vmKey, x: x, y: y, at: now}
		return false
	}
	dx := x - m.anchor.x
	if dx < 0 {
		dx = -dx
	}
	dy := y - m.anchor.y
	if dy < 0 {
		dy = -dy
	}
	if dx+dy >= threshold {
		m.anchor = moveAnchor{vmKey: vmKey, x: x, y: y, at: now}
		return true
	}
	m.anchor.at = now
	return false
}
