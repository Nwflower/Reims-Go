package supervisor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
)

type waitingRuntime struct {
	*fakeRuntime
	started chan struct{}
}

func (r *waitingRuntime) RequestGracefulShutdown(ctx context.Context, _ uint64) (GracefulOutcome, error) {
	close(r.started)
	<-ctx.Done()
	return GracefulNotSent, ctx.Err()
}

type cardSink func(overlay.CardState) error

func (f cardSink) UpdateSync(c overlay.CardState) error { return f(c) }

func TestDisconnectRefreshesEveryInteractiveState(t *testing.T) {
	for _, state := range []journal.SessionState{journal.StateActiveGuest, journal.StateExitPrompt, journal.StatePreFrameEscape, journal.StateShuttingDown} {
		t.Run(string(state), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			events := make(chan PromptEvent, 12)
			rt := &waitingRuntime{fakeRuntime: &fakeRuntime{}, started: make(chan struct{})}
			if state == journal.StatePreFrameEscape {
				rt.firstFrameErrs = []error{firstframe.ErrTimeout}
			}
			if state == journal.StateExitPrompt || state == journal.StateShuttingDown {
				events <- PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+F12", Channel: overlay.ChannelKeyboardHook}
			}
			events <- PromptEvent{Kind: "control_disconnected", SessionGen: 2}
			events <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionForceStop}
			lost := PromptEvent{Kind: "control_disconnected", SessionGen: 1}
			if state == journal.StateShuttingDown {
				events <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionShutdown}
				go func() {
					select {
					case <-rt.started:
						events <- lost
					case <-ctx.Done():
					}
				}()
			} else {
				events <- lost
			}
			offered := false
			sink := cardSink(func(c overlay.CardState) error {
				for _, b := range c.Buttons {
					if b.Action == overlay.ActionForceStop && b.Enabled {
						if c.SessionGen != 1 || !b.Danger {
							t.Fatalf("invalid force card %+v", c)
						}
						offered = true
						events <- PromptEvent{Kind: "action", SessionGen: 1, Action: b.Action}
					}
				}
				return nil
			})
			sup := New(Config{Store: journal.NewStore(t.TempDir()), Runtime: rt, Host: &fakeHost{}, Overlay: sink, Events: events})
			if err := sup.Run(ctx); err != nil || !offered || !sup.controlLost || rt.forceCalls != 1 {
				t.Fatalf("err=%v offered=%v lost=%v force=%d", err, offered, sup.controlLost, rt.forceCalls)
			}
			if state == journal.StateShuttingDown {
				select {
				case <-rt.started:
				default:
					t.Fatal("stale disconnect admitted force")
				}
			}
		})
	}
}

func TestInvisibleMenuRetainsOwnershipUntilConfirmedExit(t *testing.T) {
	for _, mode := range []overlay.Mode{overlay.ModeHidden, overlay.ModeExitPrompt, overlay.ModeForceConfirm, overlay.ModePreFrameEscape} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			rt, host := &fakeRuntime{}, &fakeHost{}
			events := make(chan PromptEvent)
			if mode == overlay.ModePreFrameEscape {
				rt.firstFrameErrs = []error{firstframe.ErrTimeout}
			}
			failed := errors.New("paint failed")
			sink := cardSink(func(c overlay.CardState) error {
				if c.Mode == mode {
					return failed
				}
				return nil
			})
			store := journal.NewStore(t.TempDir())
			sup := New(Config{Store: store, Runtime: rt, Host: host, Events: events, Overlay: sink})
			done := make(chan error, 1)
			go func() { done <- sup.Run(t.Context()) }()
			send := func(ev PromptEvent) {
				select {
				case events <- ev:
				case err := <-done:
					t.Fatalf("premature exit: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("supervisor stopped reading lifecycle events")
				}
			}
			switch mode {
			case overlay.ModeExitPrompt:
				send(PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+F12"})
			case overlay.ModeForceConfirm:
				send(PromptEvent{Kind: "control_disconnected", SessionGen: 1})
			}
			send(PromptEvent{Kind: "action", SessionGen: 0, Action: overlay.ActionForceStop})
			send(PromptEvent{Kind: "action", SessionGen: 2, Action: overlay.ActionForceStop})
			send(PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionForceStop})
			send(PromptEvent{Kind: "vmm_exited", SessionGen: 2})
			if !errors.Is(sup.OverlayError(), failed) || sup.State() == journal.StateFaultRecovery {
				t.Fatal("overlay loss did not degrade in place")
			}
			if lock, err := store.TryAcquireSessionLock(); !errors.Is(err, journal.ErrSessionActive) {
				if lock != nil {
					lock.Release()
				}
				t.Fatalf("session lock released early: %v", err)
			}
			if host.desktopRestored || rt.forceCalls != 0 || rt.acpiCalls != 0 {
				t.Fatal("unexpected restore or shutdown before guest exit")
			}
			send(PromptEvent{Kind: "vmm_exited", SessionGen: 1})
			select {
			case err := <-done:
				if err != nil || !sup.overlayDegraded || !rt.stopped || rt.forceCalls != 0 || !host.desktopRestored || sup.State() != journal.StateCompleted {
					t.Fatalf("exit: %v state=%v", err, sup.State())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("confirmed exit did not restore desktop")
			}
			if err := store.CheckPreflightClean(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type delayedVerification struct {
	*fakeRuntime
	checked chan struct{}
	exited  chan struct{}
}

func (r *delayedVerification) VerifyStopped(context.Context, uint64) (bool, error) {
	select {
	case <-r.exited:
		return true, nil
	default:
		select {
		case r.checked <- struct{}{}:
		default:
		}
		return false, errors.New("identity unavailable")
	}
}

func TestDegradedWaitRetriesAfterEventStreamCloses(t *testing.T) {
	events := make(chan PromptEvent, 1)
	events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
	close(events)
	rt := &delayedVerification{
		fakeRuntime: &fakeRuntime{waitExitErr: ErrVMMExitUnconfirmed},
		checked:     make(chan struct{}, 1), exited: make(chan struct{}),
	}
	sink := cardSink(func(card overlay.CardState) error {
		if card.Mode == overlay.ModeHidden {
			return errors.New("paint failed")
		}
		return nil
	})
	store := journal.NewStore(t.TempDir())
	sup := New(Config{Store: store, Runtime: rt, Host: &fakeHost{}, Events: events, Overlay: sink})
	done := make(chan error, 1)
	go func() { done <- sup.Run(t.Context()) }()
	select {
	case <-rt.checked:
	case err := <-done:
		t.Fatalf("returned without verification: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("lost exit verification")
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrSessionActive) {
		t.Fatalf("unconfirmed exit released lock: %v", err)
	}
	close(rt.exited)
	select {
	case err := <-done:
		if err != nil || rt.forceCalls != 0 || sup.State() != journal.StateCompleted {
			t.Fatalf("verified exit: %v state=%v", err, sup.State())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not recover after verified exit")
	}
}

func TestDegradedShutdownSingleShot(t *testing.T) {
	for _, trigger := range []string{"cancel", "hotkey", "action", "progress"} {
		t.Run(trigger, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			events := make(chan PromptEvent, 12)
			rt := &waitingRuntime{fakeRuntime: &fakeRuntime{}, started: make(chan struct{})}
			failed := make(chan struct{})
			var sup *Supervisor
			sink := cardSink(func(c overlay.CardState) error {
				if (trigger != "progress" && sup.State() == journal.StateWaitFirstFrame && c.Mode == overlay.ModeHidden) ||
					(trigger == "progress" && sup.State() == journal.StateShuttingDown) {
					close(failed)
					return errors.New("paint failed")
				}
				return nil
			})
			sup = New(Config{Store: journal.NewStore(t.TempDir()), Runtime: rt, Host: &fakeHost{}, Events: events, Overlay: sink})
			hotkey := PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+F12"}
			action := PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionShutdown}
			if trigger == "progress" {
				events <- hotkey
				events <- action
			}
			done := make(chan error, 1)
			go func() { done <- sup.Run(ctx) }()
			select {
			case <-failed:
			case <-time.After(5 * time.Second):
				t.Fatal("missing paint failure")
			}
			switch trigger {
			case "cancel":
				cancel()
			case "hotkey":
				events <- hotkey
			case "action":
				events <- action
			}
			select {
			case <-rt.started:
			case <-time.After(5 * time.Second):
				t.Fatal("missing ACPI request")
			}
			cancel()
			events <- hotkey
			events <- action
			events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
			select {
			case err := <-done:
				if err != nil || !rt.stopped || rt.forceCalls != 0 {
					t.Fatalf("exit: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("did not confirm exit")
			}
		})
	}
}

func TestDegradedShutdownOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		outcome     GracefulOutcome
		err         error
		cancelFirst bool
		wantCalls   int
	}{
		{"not_sent_retry_hotkey", GracefulNotSent, errors.New("pipe busy"), false, 2},
		{"not_sent_retry_cancel", GracefulNotSent, errors.New("pipe busy"), true, 2},
		{"sent_ack_timeout", GracefulSentAck, driver.ErrGracefulShutdownTimeout, false, 1},
		{"indeterminate", GracefulIndeterminate, errors.New("lost reply"), false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				events := make(chan PromptEvent, 4)
				rt := &fakeRuntime{
					acpiOutcomes: []GracefulOutcome{tc.outcome, GracefulSentAck},
					acpiErrs:     []error{tc.err},
				}
				store, host := journal.NewStore(t.TempDir()), &fakeHost{}
				sink := cardSink(func(c overlay.CardState) error {
					if c.Mode == overlay.ModeHidden && !host.desktopRestored {
						return errors.New("paint failed")
					}
					return nil
				})
				sup := New(Config{Store: store, Runtime: rt, Host: host, Events: events, Overlay: sink})
				done := make(chan error, 1)
				go func() { done <- sup.Run(ctx) }()
				hotkey := PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+F12"}
				events <- hotkey
				synctest.Wait()
				if !sup.overlayDegraded || rt.acpiCalls != 1 {
					t.Errorf("degraded=%v initial ACPI calls=%d", sup.overlayDegraded, rt.acpiCalls)
				}

				// The first outcome has been consumed. Advance past hotkey dedup
				// so the claim alone determines whether another request is sent.
				time.Sleep(300 * time.Millisecond)
				force := PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionForceStop}
				events <- force
				if tc.cancelFirst {
					cancel()
				} else {
					events <- hotkey
				}
				synctest.Wait()
				if rt.acpiCalls != tc.wantCalls {
					t.Errorf("after retry: ACPI calls=%d, want %d", rt.acpiCalls, tc.wantCalls)
				}
				cancel()
				events <- PromptEvent{Kind: "control_disconnected", SessionGen: 1}
				events <- force
				synctest.Wait()
				if !sup.controlLost || rt.forceCalls != 0 || rt.acpiCalls != tc.wantCalls || host.desktopRestored {
					t.Errorf("lost=%v force=%d ACPI=%d restored=%v", sup.controlLost, rt.forceCalls, rt.acpiCalls, host.desktopRestored)
				}
				if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrSessionActive) {
					t.Errorf("session lock lost before VMM exit: %v", err)
				}
				events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil || !rt.stopped || !host.desktopRestored || rt.forceCalls != 0 {
						t.Errorf("exit: %v stopped=%v restored=%v force=%d", err, rt.stopped, host.desktopRestored, rt.forceCalls)
					}
				default:
					t.Fatal("did not finish after VMM exit")
				}
			})
		})
	}
}

func TestShutdownIgnoresInputFlood(t *testing.T) {
	events := make(chan PromptEvent, 1024)
	hotkey := PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+F12"}
	events <- hotkey
	events <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionShutdown}
	for range 300 {
		events <- hotkey
		events <- PromptEvent{Kind: "action", SessionGen: 0, Action: overlay.ActionForceStop}
		events <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionContinueWait}
	}
	events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
	rt := &waitingRuntime{fakeRuntime: &fakeRuntime{}, started: make(chan struct{})}
	sup := New(Config{Store: journal.NewStore(t.TempDir()), Runtime: rt, Host: &fakeHost{}, Events: events})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := sup.Run(ctx); err != nil || !rt.stopped || rt.forceCalls != 0 || sup.State() != journal.StateCompleted {
		t.Fatalf("shutdown flood: %v state=%v", err, sup.State())
	}
}

func TestDisconnectRejectsPreviousAndMissingGeneration(t *testing.T) {
	for _, gen := range []uint64{1, 0} {
		t.Run(fmt.Sprintf("gen2_from_%d", gen), func(t *testing.T) {
			s := New(Config{})
			s.activeSessionGen = 2
			handled, res, err := s.handleSharedEvent(t.Context(), PromptEvent{Kind: "control_disconnected", SessionGen: gen})
			if !handled || s.controlLost || res != "" || err != nil {
				t.Errorf("gen 2 accepted disconnect from %d", gen)
			}
		})
	}
}

func TestRecoveryOverlayErrorsAreDiagnostic(t *testing.T) {
	events := make(chan PromptEvent, 1)
	events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
	host := &fakeHost{}
	progress, hide := errors.New("progress"), errors.New("hide")
	sup := New(Config{Store: journal.NewStore(t.TempDir()), Runtime: &fakeRuntime{}, Host: host, Events: events})
	sup.cfg.Overlay = cardSink(func(overlay.CardState) error {
		switch sup.State() {
		case journal.StateRestoreHost:
			return progress
		case journal.StateRelaunchWails:
			return hide
		}
		return nil
	})
	if err := sup.Run(t.Context()); err != nil || !host.desktopRestored || !host.wailsRelaunched || sup.State() != journal.StateCompleted ||
		!errors.Is(sup.OverlayError(), progress) || !errors.Is(sup.OverlayError(), hide) {
		t.Fatalf("restore: %v diagnostics=%v", err, sup.OverlayError())
	}
}
