package overlay

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestHotkeyDeduplicator250msWindowAndSessionGenCheck(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	d := NewHotkeyDeduplicator(250 * time.Millisecond)
	d.now = func() time.Time { return now }

	// Stale or zero sessionGen MUST be rejected.
	if d.Accept(0, 0, "Ctrl+Shift+F", ChannelKeyboardHook) {
		t.Fatal("zero sessionGen must be rejected")
	}
	if d.Accept(5, 4, "Ctrl+Shift+F", ChannelEngineIPC) {
		t.Fatal("mismatched sessionGen must be rejected")
	}

	// First channel fires; simultaneous sibling channels within 250ms are suppressed.
	if !d.Accept(5, 5, "Ctrl+Shift+F", ChannelKeyboardHook) {
		t.Fatal("first trigger should be accepted")
	}
	now = now.Add(40 * time.Millisecond)
	if d.Accept(5, 5, "ctrl+shift+f", ChannelRegisterHotKey) {
		t.Fatal("duplicate RegisterHotKey within 250ms must be suppressed")
	}
	now = now.Add(100 * time.Millisecond)
	if d.Accept(5, 5, "Ctrl+Shift+F", ChannelEngineIPC) {
		t.Fatal("duplicate engine input.hotkey within 250ms must be suppressed")
	}

	// Past 250ms window, next deliberate press is accepted.
	now = now.Add(120 * time.Millisecond)
	if !d.Accept(5, 5, "Ctrl+Shift+F", ChannelKeyboardHook) {
		t.Fatal("trigger past 250ms window should be accepted")
	}
}

func TestCardModelKeyboardNavigationAndPreFrameEscapeGate(t *testing.T) {
	// 1. ExitPrompt with unsupported persistent suspend + Park supported -> honest label.
	exitCard := NewExitPromptCard("ubuntu-dev", SuspendOption{
		PersistentSupported: false,
		ParkSupported:       true,
	})
	if exitCard.Buttons[1].Action != ActionPark || !exitCard.Buttons[1].Enabled {
		t.Fatalf("expected honest Park button, got %+v", exitCard.Buttons[1])
	}
	// Esc on ExitPrompt cancels back to guest.
	if act := exitCard.HandleKey(KeyEscape); act != ActionCancel {
		t.Fatalf("ExitPrompt Esc = %q, want cancel", act)
	}
	// Tab -> Park -> Enter.
	if act := exitCard.HandleKey(KeyTab); act != ActionNone || exitCard.FocusIndex != 1 {
		t.Fatalf("Tab focus = (%q, %d), want (none, 1)", act, exitCard.FocusIndex)
	}
	if act := exitCard.HandleKey(KeyEnter); act != ActionPark {
		t.Fatalf("Enter on Park = %q, want park", act)
	}

	// 2. Unsupported actions do not appear on the exit card.
	noSuspend := NewExitPromptCard("macos-dev", SuspendOption{})
	if len(noSuspend.Buttons) != 2 || noSuspend.Buttons[1].Action != ActionCancel {
		t.Fatal("suspend button must be omitted when neither persistent nor park supported")
	}
	noSuspend.HandleKey(KeyTab)
	if noSuspend.FocusIndex != 1 {
		t.Fatalf("Tab should focus Cancel (idx 1), got %d", noSuspend.FocusIndex)
	}

	// 3. PreFrameEscape: Esc MUST return ActionContinueWait, NEVER ActionCancel!
	preFrame := NewPreFrameEscapeCard("ubuntu-dev", "waiting for display", false)
	if act := preFrame.HandleKey(KeyEscape); act != ActionContinueWait {
		t.Fatalf("PreFrameEscape Esc = %q, want continue_wait (must NEVER bypass FirstFrameGate)", act)
	}

	// 4. ForceConfirm: Esc MUST return ActionContinueWait, NEVER ActionForceStop!
	forceCard := NewForceConfirmCard("ubuntu-dev", "ACPI timed out")
	if act := forceCard.HandleKey(KeyEscape); act != ActionContinueWait {
		t.Fatalf("ForceConfirm Esc = %q, want continue_wait", act)
	}
}

func TestWindowManagerConcurrentUpdateSyncCompletesAndPaints(t *testing.T) {
	wm, err := StartWindowManager(nil)
	if err != nil {
		t.Fatalf("StartWindowManager: %v", err)
	}
	defer wm.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		pct := (i + 1) * 15
		go func(p int) {
			defer wg.Done()
			errs <- wm.UpdateSync(NewProgressCard("Test", "Concurrent paint sync", p))
		}(pct)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent UpdateSync hung (lost syncAck)")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("UpdateSync failed: %v", err)
		}
	}
	if err := wm.UpdateSync(CardState{Mode: ModeHidden}); err != nil {
		t.Fatalf("UpdateSync(ModeHidden): %v", err)
	}
}

func TestWindowManagerConcurrentMixedShowAndHidePaintsEveryVisibleState(t *testing.T) {
	wm, err := StartWindowManager(nil)
	if err != nil {
		t.Fatalf("StartWindowManager: %v", err)
	}
	defer wm.Close()

	before := wm.PaintCount()
	states := []CardState{
		NewProgressCard("Boot", "Step 1", 20),
		{Mode: ModeHidden},
		NewExitPromptCard("vm-1", SuspendOption{ParkSupported: true}),
		{Mode: ModeHidden},
		NewProgressCard("Boot", "Step 2", 65),
		{Mode: ModeHidden},
		NewPreFrameEscapeCard("vm-1", "Waiting", false),
		{Mode: ModeHidden},
	}
	const visibleCount = 4

	var wg sync.WaitGroup
	errs := make(chan error, len(states))
	for _, st := range states {
		wg.Add(1)
		s := st
		go func() {
			defer wg.Done()
			errs <- wm.UpdateSync(s)
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("mixed concurrent show/hide UpdateSync hung")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("mixed UpdateSync failed: %v", err)
		}
	}
	if runtime.GOOS == "windows" {
		painted := wm.PaintCount() - before
		if painted < visibleCount {
			t.Fatalf("painted=%d, want >= %d (trailing ModeHidden must NEVER mask unpainted visible state)", painted, visibleCount)
		}
	}
}

func TestParseHotkeyChordAndHostRegistration(t *testing.T) {
	mods, vk, err := ParseHotkeyChord("Ctrl+Shift+F12")
	if err != nil {
		t.Fatalf("ParseHotkeyChord(Ctrl+Shift+F12): %v", err)
	}
	if mods != (modControl|modShift|modNoRepeat) || vk != 0x7B {
		t.Fatalf("got mods=0x%x vk=0x%x, want 0x%x / 0x7b", mods, vk, modControl|modShift|modNoRepeat)
	}
	for _, bad := range []string{"", "F12", "Ctrl+Shift", "Ctrl+A+B", "Ctrl+UnknownKey"} {
		if _, _, err := ParseHotkeyChord(bad); err == nil {
			t.Fatalf("ParseHotkeyChord(%q) = nil, want error", bad)
		}
	}
	if runtime.GOOS == "windows" {
		// Use an obscure F23 chord unlikely to collide with user shortcuts on the host.
		hk, err := StartHostExitHotkey("Ctrl+Alt+Shift+F23", nil)
		if err != nil {
			t.Fatalf("StartHostExitHotkey(Ctrl+Alt+Shift+F23): %v", err)
		}
		hk.Close()
	}
}
