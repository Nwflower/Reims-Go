package host

import "testing"

func TestWheelIndexSnapshotAndTargetReuse(t *testing.T) {
	s := NewInputService(nil)
	defer s.Close()
	targets := []IMETarget{{PID: 42, VMName: "x"}}
	s.SetTargets(targets)
	first := s.targetByPID.Load()
	s.SetTargets([]IMETarget{{PID: 42, VMName: "x"}})
	if s.targetByPID.Load() != first {
		t.Fatal("unchanged targets rebuilt")
	}
	targets[0].SessionGen++
	s.SetTargets(targets)
	if s.targetByPID.Load() == first {
		t.Fatal("new session missed")
	}
	s.SetTargets(nil)
	names := map[string]bool{"x": true, "y": false}
	s.SetFilterRules([]InputFilterRule{
		{Event: "MOUSE_WHEEL", Transform: "invert", Axis: " horizontal ", VMNames: names},
		{Event: "mouse_wheel", Transform: "INVERT", Vertical: true},
		{Event: "other", Transform: "invert", Axis: "both"},
	})
	delete(names, "x")
	idx := s.rules.Load()
	for _, name := range []string{"x", "y", "z"} {
		if d, ok := idx.eval(name, false, 120); !ok || d != -120 {
			t.Fatal("global vertical rule lost")
		}
		if _, ok := idx.eval(name, true, 120); ok != (name == "x") {
			t.Errorf("horizontal %s = %v", name, ok)
		}
	}
	s.SetFilterRules(nil)
	if s.rules.Load().matches(targets) || !idx.matches(targets) {
		t.Fatal("published rule snapshots must be independent")
	}
}

func TestEvalWheelFilterAndOnDemandLifecycle(t *testing.T) {
	rules := []InputFilterRule{{
		ID:         "sample-wheel-filter",
		PluginID:   "example.input.wheel-filter",
		Event:      "mouse_wheel",
		Axis:       "vertical",
		Transform:  "invert",
		Scope:      "vm_foreground",
		VMNames:    map[string]bool{"mac1": true},
		Vertical:   true,
		Horizontal: false,
	}}

	idx := compileWheelRules(rules)
	// Matching VM + vertical axis -> inverted.
	if d, ok := idx.eval("mac1", false, 120); !ok || d != -120 {
		t.Fatalf("vertical mac1 = (%d, %v), want (-120, true)", d, ok)
	}
	// Non-matching horizontal axis -> untouched.
	if d, ok := idx.eval("mac1", true, 120); ok || d != 120 {
		t.Fatalf("horizontal mac1 = (%d, %v), want (120, false)", d, ok)
	}
	// Non-matching VM -> untouched.
	if d, ok := idx.eval("mac2", false, 120); ok || d != 120 {
		t.Fatalf("vertical mac2 = (%d, %v), want (120, false)", d, ok)
	}
	// Overflow guard for -32768.
	if d, ok := idx.eval("mac1", false, -32768); !ok || d != 32767 {
		t.Fatalf("overflow guard = (%d, %v), want (32767, true)", d, ok)
	}

	// On-demand hook lifecycle: no hook installed until BOTH rule AND matching target exist.
	svc := NewInputService(nil)
	defer svc.Close()

	if svc.IsMouseHookInstalled() {
		t.Fatal("mouse hook must NOT be installed when no rules exist")
	}
	svc.SetFilterRules(rules)
	if svc.IsMouseHookInstalled() {
		t.Fatal("mouse hook must NOT be installed when no matching VM is running")
	}
	svc.SetTargets([]IMETarget{{PID: 1234, VMName: "mac2"}})
	if svc.IsMouseHookInstalled() {
		t.Fatal("mouse hook must NOT be installed when running VM does not match rule")
	}
	svc.SetTargets([]IMETarget{{PID: 1234, VMName: "mac1"}})
	if !svc.IsMouseHookInstalled() {
		t.Fatal("mouse hook SHOULD be installed when matching VM is running")
	}
	// Disable plugin (clear rules) -> hook immediately uninstalled.
	svc.SetFilterRules(nil)
	if svc.IsMouseHookInstalled() {
		t.Fatal("mouse hook MUST be uninstalled when filter rules are cleared")
	}
}
