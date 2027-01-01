package console

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestFyRunBindingSwitchReleasesOldHeldInputs(t *testing.T) {
	oldRec := &fyRunRecorder{}
	newRec := &fyRunRecorder{}
	endpoint := "fyrun://old"
	m := NewManagerWithResolver(func(context.Context, string) string { return endpoint }).WithFyRun(func(ep string) FyRunClient {
		if ep == "old" {
			return oldRec
		}
		return newRec
	})
	defer m.Close()

	dir := t.TempDir()
	// Hold key "a" on the old endpoint.
	if err := m.SendKey(t.Context(), dir, "a", true); err != nil {
		t.Fatalf("initial SendKey down: %v", err)
	}
	// Switch endpoint to a new target; old held key must be released before discarding old state.
	endpoint = "fyrun://new"
	if err := m.SendKey(t.Context(), dir, "b", true); err != nil {
		t.Fatalf("second SendKey down: %v", err)
	}
	wantOld := []keyReport{{4, true}, {4, false}}
	if !slices.Equal(oldRec.keys, wantOld) {
		t.Fatalf("old endpoint keys = %+v, want %+v", oldRec.keys, wantOld)
	}
}

func TestFyRunExecuteStillSendsKeyUpAfterDownFailure(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	// Key "a" (usage 4) is already held before the batch report.
	if err := m.SendKey(t.Context(), dir, "a", true); err != nil {
		t.Fatalf("hold a: %v", err)
	}
	r.keys = nil
	r.onKey = func(_ context.Context, down bool) error {
		if down {
			return errors.New("press failed")
		}
		return nil
	}
	// Report tries to press "b" (usage 5, fails), press "v" (usage 25, must be skipped),
	// and release previously held "a" (usage 4, MUST still be sent!).
	bTrue, bFalse := true, false
	report := map[string]any{
		"events": []map[string]any{
			{"type": "key", "data": map[string]any{"down": &bTrue, "key": map[string]any{"type": "qcode", "data": "b"}}},
			{"type": "key", "data": map[string]any{"down": &bTrue, "key": map[string]any{"type": "qcode", "data": "v"}}},
			{"type": "key", "data": map[string]any{"down": &bFalse, "key": map[string]any{"type": "qcode", "data": "a"}}},
		},
	}
	err := m.runFyRun(dir, &fyRunSession{fyRunState: &fyRunState{client: r, endpoint: "test"}, ctx: t.Context()}, binding{}, func(conn qmpSession) error {
		return conn.Execute("input-send-event", report)
	})
	if err == nil {
		t.Fatal("expected Execute error from failed press")
	}
	// Expect: b down (failed), a up (released!), and defer releases b up; v down must NOT be sent.
	var sawAUp, sawVDown bool
	for _, k := range r.keys {
		if k.code == 4 && !k.down {
			sawAUp = true
		}
		if k.code == 25 && k.down {
			sawVDown = true
		}
	}
	if !sawAUp {
		t.Fatalf("previously held key 'a' was not released after press failure: %+v", r.keys)
	}
	if sawVDown {
		t.Fatalf("subsequent press 'v' should not be sent after earlier press failed: %+v", r.keys)
	}
}

func TestFyRunReleaseInputsContinuesAfterHIDError(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	_ = m
	bFalse := false
	report := map[string]any{
		"events": []map[string]any{
			{"type": "key", "data": map[string]any{"down": &bFalse, "key": map[string]any{"type": "qcode", "data": "bad-usb-key"}}},
			{"type": "key", "data": map[string]any{"down": &bFalse, "key": map[string]any{"type": "qcode", "data": "a"}}},
			{"type": "btn", "data": map[string]any{"down": &bFalse, "button": "left"}},
		},
	}
	s := &fyRunSession{fyRunState: &fyRunState{client: r, endpoint: "test", buttons: 1, held: map[uint16]bool{4: true}}, ctx: t.Context()}
	_ = dir
	err := s.Execute("input-send-event", report)
	if err == nil {
		t.Fatal("expected HID mapping error to be reported")
	}
	if !slices.Equal(r.keys, []keyReport{{4, false}}) {
		t.Fatalf("valid key release skipped after HID error: keys=%+v", r.keys)
	}
	if len(r.pointers) != 1 || r.pointers[0].buttons != 0 {
		t.Fatalf("valid button release skipped after HID error: pointers=%+v", r.pointers)
	}
}

func TestFyRunExecutePressStillFailsAtomicallyOnHIDError(t *testing.T) {
	_, r, _ := newFyRunManager(t)
	bTrue := true
	report := map[string]any{
		"events": []map[string]any{
			{"type": "key", "data": map[string]any{"down": &bTrue, "key": map[string]any{"type": "qcode", "data": "bad-usb-key"}}},
			{"type": "key", "data": map[string]any{"down": &bTrue, "key": map[string]any{"type": "qcode", "data": "a"}}},
		},
	}
	s := &fyRunSession{fyRunState: &fyRunState{client: r, endpoint: "test"}, ctx: t.Context()}
	if err := s.Execute("input-send-event", report); err == nil {
		t.Fatal("expected HID mapping error for press report")
	}
	if len(r.keys) != 0 {
		t.Fatalf("press report sent partial keys after HID error: %+v", r.keys)
	}
}
