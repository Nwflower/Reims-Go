package host

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// InputFilterRule is a host-evaluated declarative input filter contributed by
// L1 plugins. No plugin code ever runs inside the low-level Win32 hook callback.
type InputFilterRule struct {
	ID         string          `json:"id"`
	PluginID   string          `json:"plugin_id"`
	Event      string          `json:"event"`              // "mouse_wheel"
	Axis       string          `json:"axis"`               // "vertical" | "horizontal" | "both"
	Transform  string          `json:"transform"`          // "invert"
	Scope      string          `json:"scope"`              // "vm_foreground"
	VMNames    map[string]bool `json:"vm_names,omitempty"` // empty = all VMs; non-empty = targeted VMs
	Vertical   bool            `json:"vertical"`
	Horizontal bool            `json:"horizontal"`
}

type wheelMask uint8

const (
	invertVertical wheelMask = 1 << iota
	invertHorizontal
	installHook
)

type wheelIndex struct {
	all  wheelMask
	byVM map[string]wheelMask
}

func compileWheelRules(rules []InputFilterRule) *wheelIndex {
	idx := &wheelIndex{byVM: make(map[string]wheelMask)}
	for _, r := range rules {
		if !strings.EqualFold(r.Event, "mouse_wheel") || !strings.EqualFold(r.Transform, "invert") {
			continue
		}
		var mask wheelMask
		axis := strings.ToLower(strings.TrimSpace(r.Axis))
		if r.Horizontal || axis == "horizontal" || axis == "both" {
			mask |= invertHorizontal
		}
		if r.Vertical || axis == "vertical" || axis == "both" || (axis == "" && !r.Horizontal) {
			mask |= invertVertical
		}
		// An omitted axis defaults to vertical for evaluation, but on its
		// own did not opt in to installing a global hook.
		if r.Vertical || r.Horizontal || r.Axis != "" {
			mask |= installHook
		}
		if len(r.VMNames) == 0 {
			idx.all |= mask
		}
		for name, enabled := range r.VMNames {
			if enabled {
				idx.byVM[name] |= mask
			}
		}
	}
	return idx
}

func (idx *wheelIndex) mask(name string) wheelMask {
	return idx.all | idx.byVM[name]
}

func (idx *wheelIndex) eval(vmName string, horizontal bool, delta int16) (int16, bool) {
	axis := invertVertical
	if horizontal {
		axis = invertHorizontal
	}
	if delta == 0 || idx.mask(vmName)&axis == 0 {
		return delta, false
	}
	if delta == -32768 {
		return 32767, true
	}
	return -delta, true
}

func (idx *wheelIndex) matches(targets []IMETarget) bool {
	for _, target := range targets {
		if target.PID > 0 && idx.mask(target.VMName)&installHook != 0 {
			return true
		}
	}
	return false
}

// InputService unifies low-level keyboard (IME bridge) and on-demand low-level
// mouse (declarative inputFilters) hooks behind one reversible host service (§5.4).
type InputService struct {
	mu          sync.Mutex
	onIMEText   func(target IMETarget, text string)
	imeEnabled  bool
	imeBridge   *IMEBridge
	targets     []IMETarget
	targetByPID atomic.Pointer[map[uint32]IMETarget]
	rules       atomic.Pointer[wheelIndex]
	mouseHook   *mouseWheelHook
	retryHook   bool
	closed      bool
}

// NewInputService constructs an inactive InputService. No OS hooks are installed
// until EnableIME or SetFilterRules + matching targets require them (§8.1).
func NewInputService(onIMEText func(target IMETarget, text string)) *InputService {
	s := &InputService{
		onIMEText: onIMEText,
	}
	emptyTargets := make(map[uint32]IMETarget)
	s.targetByPID.Store(&emptyTargets)
	s.rules.Store(compileWheelRules(nil))
	return s
}

// EnableIME starts or stops the low-level keyboard hook for remote IME bridging.
func (s *InputService) EnableIME(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.imeEnabled = enabled
	if enabled {
		if s.imeBridge == nil {
			b, err := StartIMEBridge(s.onIMEText)
			if err != nil {
				return err
			}
			b.SetTargets(s.targets)
			s.imeBridge = b
		}
		return nil
	}
	if s.imeBridge != nil {
		s.imeBridge.Close()
		s.imeBridge = nil
	}
	return nil
}

// SetTargets updates the active running VM PIDs and reconciles the on-demand
// mouse hook so it is installed ONLY while a matching VM is running (§5.4).
func (s *InputService) SetTargets(targets []IMETarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if slices.Equal(s.targets, targets) {
		if s.retryHook {
			s.reconcileMouseHookLocked()
		}
		return
	}
	cp := append([]IMETarget(nil), targets...)
	s.targets = cp
	m := make(map[uint32]IMETarget, len(cp))
	for _, t := range cp {
		if t.PID > 0 {
			m[t.PID] = t
		}
	}
	s.targetByPID.Store(&m)
	if s.imeBridge != nil {
		s.imeBridge.SetTargets(cp)
	}
	s.reconcileMouseHookLocked()
}

// SetFilterRules replaces the active declarative input filters and installs or
// uninstalls the low-level mouse hook on demand (§5.4).
func (s *InputService) SetFilterRules(rules []InputFilterRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.rules.Store(compileWheelRules(rules))
	s.reconcileMouseHookLocked()
}

// IsKeyboardHookInstalled reports whether the IME keyboard hook is active.
func (s *InputService) IsKeyboardHookInstalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.imeBridge != nil
}

// IsMouseHookInstalled reports whether the on-demand mouse wheel hook is active.
func (s *InputService) IsMouseHookInstalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mouseHook != nil
}

func (s *InputService) reconcileMouseHookLocked() {
	need := s.rules.Load().matches(s.targets)
	s.retryHook = false
	if need && s.mouseHook == nil {
		if mh, err := startMouseWheelHook(s); err == nil {
			s.mouseHook = mh
		} else {
			s.retryHook = true
		}
	} else if !need && s.mouseHook != nil {
		s.mouseHook.Close()
		s.mouseHook = nil
	}
}

// Close tears down both keyboard and mouse hooks cleanly with zero residue.
func (s *InputService) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	ib := s.imeBridge
	mh := s.mouseHook
	s.imeBridge = nil
	s.mouseHook = nil
	s.mu.Unlock()

	if ib != nil {
		ib.Close()
	}
	if mh != nil {
		mh.Close()
	}
}
