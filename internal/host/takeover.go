package host

import (
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultTakeoverMoveThresholdPx is the minimum cursor displacement inside a
// VM window client area before pure mouse movement triggers user takeover.
// Keyboard presses, mouse clicks, and scroll wheel events trigger immediately.
const DefaultTakeoverMoveThresholdPx = 24

const (
	takeoverWMKeyDown     = 0x0100
	takeoverWMSysKeyDown  = 0x0104
	takeoverWMLButtonDown = 0x0201
	takeoverWMLButtonUp   = 0x0202
	takeoverWMRButtonDown = 0x0204
	takeoverWMRButtonUp   = 0x0205
	takeoverWMMButtonDown = 0x0207
	takeoverWMMButtonUp   = 0x0208
	takeoverWMMouseWheel  = 0x020A
	takeoverWMXButtonDown = 0x020B
	takeoverWMXButtonUp   = 0x020C
	takeoverWMMouseHWheel = 0x020E

	takeoverVKTab       = 0x09
	takeoverVKMenu      = 0x12
	takeoverVKEscape    = 0x1B
	takeoverVKLWin      = 0x5B
	takeoverVKRWin      = 0x5C
	takeoverVKLMenu       = 0xA4
	takeoverVKRMenu       = 0xA5
	takeoverLLKHFLowerInj = 0x00000002
	takeoverLLKHFInjected = 0x00000010
	takeoverLLKHFAlt      = 0x00000020
)

// TakeoverTarget configures how TakeoverMonitor treats host input for one VM PID.
// When LockInput is false, physical host input passes through and triggers onTakeover.
// When LockInput is true, physical host input aimed at the VM is swallowed while
// Windows host escape shortcuts (Alt+Tab, Alt+Esc, Win) and key-ups remain free.
type TakeoverTarget struct {
	VMKey     string
	LockInput bool
}

type moveAnchor struct {
	vmKey string
	x, y  int32
	at    time.Time
}

// TakeoverMonitor watches physical host keyboard and mouse activity over
// targeted VM windows and either notifies onTakeover or locks out interfering
// input depending on each target's LockInput setting.
type TakeoverMonitor struct {
	onTakeover func(vmKey, reason string)
	onHookErr  func(err error)
	threshold  int32

	targets atomic.Pointer[map[uint32]TakeoverTarget]

	anchorMu sync.Mutex
	anchor   moveAnchor

	swallowedMouseBtns atomic.Uint32

	mu       sync.Mutex
	hookMu   sync.Mutex
	started  bool
	closed   bool
	hookGen  uint64
	stopHook func()
	startFn  func(onExit func()) (func(), error)
}

// NewTakeoverMonitor creates a takeover monitor. Platform hooks start lazily
// when SetTargets or SetTargetRules receives at least one PID.
func NewTakeoverMonitor(onTakeover func(vmKey, reason string)) *TakeoverMonitor {
	return &TakeoverMonitor{
		onTakeover: onTakeover,
		threshold:  DefaultTakeoverMoveThresholdPx,
	}
}

// SetOnHookError registers an optional callback invoked when platform input
// hooks fail to install or exit unexpectedly.
func (m *TakeoverMonitor) SetOnHookError(fn func(error)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onHookErr = fn
	m.mu.Unlock()
}

func (m *TakeoverMonitor) reportHookError(err error) {
	if err == nil {
		return
	}
	m.mu.Lock()
	cb := m.onHookErr
	m.mu.Unlock()
	if cb != nil {
		cb(err)
		return
	}
	log.Printf("takeover monitor: %v", err)
}

func (m *TakeoverMonitor) onPlatformHookExit(gen uint64) {
	m.mu.Lock()
	if !m.closed && m.started && m.hookGen == gen {
		m.started = false
		m.stopHook = nil
	}
	m.mu.Unlock()
}

// SetTargets replaces the set of monitored VM PID -> vmKey mappings using the
// default pass-through physical takeover mode (LockInput=false).
func (m *TakeoverMonitor) SetTargets(pidToVM map[uint32]string) {
	rules := make(map[uint32]TakeoverTarget, len(pidToVM))
	for pid, key := range pidToVM {
		if pid > 0 && key != "" {
			rules[pid] = TakeoverTarget{VMKey: key}
		}
	}
	m.SetTargetRules(rules)
}

// SetTargetRules replaces the set of monitored VM PID rules atomically.
func (m *TakeoverMonitor) SetTargetRules(pidToTarget map[uint32]TakeoverTarget) {
	if m == nil {
		return
	}
	cp := make(map[uint32]TakeoverTarget, len(pidToTarget))
	for pid, target := range pidToTarget {
		if pid > 0 && target.VMKey != "" {
			cp[pid] = target
		}
	}
	m.targets.Store(&cp)

	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if len(cp) == 0 {
		m.swallowedMouseBtns.Store(0)
		stop := m.stopHook
		m.stopHook = nil
		m.started = false
		m.mu.Unlock()
		if stop != nil {
			stop()
		}
		return
	}
	if !m.started {
		m.started = true
		m.hookGen++
		gen := m.hookGen
		startFn := m.startFn
		m.mu.Unlock()
		if startFn == nil {
			startFn = m.startPlatformHooks
		}
		stop, err := startFn(func() { m.onPlatformHookExit(gen) })
		if err != nil {
			m.mu.Lock()
			if m.hookGen == gen {
				m.started = false
				m.stopHook = nil
			}
			m.mu.Unlock()
			m.reportHookError(err)
			return
		}
		m.mu.Lock()
		if m.closed || m.hookGen != gen {
			if m.hookGen == gen {
				m.started = false
			}
			m.mu.Unlock()
			if stop != nil {
				stop()
			}
			return
		}
		m.stopHook = stop
	}
	m.mu.Unlock()
}

// Close tears down any active platform hooks.
func (m *TakeoverMonitor) Close() {
	if m == nil {
		return
	}
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.swallowedMouseBtns.Store(0)
	stop := m.stopHook
	m.stopHook = nil
	m.started = false
	m.mu.Unlock()
	empty := map[uint32]TakeoverTarget{}
	m.targets.Store(&empty)
	if stop != nil {
		stop()
	}
}

// shouldSwallowLockedKey returns true if a physical low-level keyboard event
// directed at an input-locked VM window must be blocked from reaching the VM.
// Host-injected events, key-up events, Alt modifier keys, Alt+Tab, Alt+Esc,
// and Windows keys are always passed through so host injection continues to
// work, the user is never trapped, and keys never stick.
func shouldSwallowLockedKey(wParam uintptr, vkCode, flags uint32) bool {
	if (flags & (takeoverLLKHFInjected | takeoverLLKHFLowerInj)) != 0 {
		return false
	}
	if wParam != takeoverWMKeyDown && wParam != takeoverWMSysKeyDown {
		return false
	}
	switch vkCode {
	case takeoverVKLWin, takeoverVKRWin, takeoverVKMenu, takeoverVKLMenu, takeoverVKRMenu:
		return false
	case takeoverVKTab, takeoverVKEscape:
		if (flags & takeoverLLKHFAlt) != 0 {
			return false
		}
	}
	return true
}

const (
	swallowedBtnLeft uint32 = 1 << iota
	swallowedBtnRight
	swallowedBtnMiddle
	swallowedBtnX1
	swallowedBtnX2
)

func lockedMouseButtonBit(wParam uintptr, mouseData uint32) (bit uint32, isDown, isUp bool) {
	switch wParam {
	case takeoverWMLButtonDown:
		return swallowedBtnLeft, true, false
	case takeoverWMLButtonUp:
		return swallowedBtnLeft, false, true
	case takeoverWMRButtonDown:
		return swallowedBtnRight, true, false
	case takeoverWMRButtonUp:
		return swallowedBtnRight, false, true
	case takeoverWMMButtonDown:
		return swallowedBtnMiddle, true, false
	case takeoverWMMButtonUp:
		return swallowedBtnMiddle, false, true
	case takeoverWMXButtonDown:
		if (mouseData >> 16) == 2 {
			return swallowedBtnX2, true, false
		}
		return swallowedBtnX1, true, false
	case takeoverWMXButtonUp:
		if (mouseData >> 16) == 2 {
			return swallowedBtnX2, false, true
		}
		return swallowedBtnX1, false, true
	default:
		return 0, false, false
	}
}

func (m *TakeoverMonitor) setSwallowedMouseBtn(bit uint32) {
	for {
		old := m.swallowedMouseBtns.Load()
		if old&bit != 0 {
			return
		}
		if m.swallowedMouseBtns.CompareAndSwap(old, old|bit) {
			return
		}
	}
}

func (m *TakeoverMonitor) clearSwallowedMouseBtn(bit uint32) bool {
	for {
		old := m.swallowedMouseBtns.Load()
		if old&bit == 0 {
			return false
		}
		if m.swallowedMouseBtns.CompareAndSwap(old, old&^bit) {
			return true
		}
	}
}

// handleLockedMouseEvent decides whether a low-level mouse event must be
// swallowed for an input-locked VM client area. Button-up events are swallowed
// ONLY when the matching button-down was swallowed by this monitor, so dragging
// from another Windows app into the locked VM and releasing never leaves the
// host app stuck in a pressed/dragging state.
func (m *TakeoverMonitor) handleLockedMouseEvent(wParam uintptr, mouseData uint32, insideLockedVM bool) bool {
	bit, isDown, isUp := lockedMouseButtonBit(wParam, mouseData)
	if !insideLockedVM {
		if isUp && bit != 0 {
			m.clearSwallowedMouseBtn(bit)
		}
		return false
	}
	if isDown && bit != 0 {
		m.setSwallowedMouseBtn(bit)
		return true
	}
	if isUp && bit != 0 {
		return m.clearSwallowedMouseBtn(bit)
	}
	return wParam == takeoverWMMouseWheel || wParam == takeoverWMMouseHWheel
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
