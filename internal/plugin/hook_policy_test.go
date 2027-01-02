package plugin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSidecarHookBlockingPolicy(t *testing.T) {
	for _, tc := range []struct {
		blocking bool
		policy   string
		block    bool
	}{{true, "block", true}, {true, "ignore", false}, {true, "", false}, {false, "", false}} {
		m := launchManifest()
		m.Contributes.Hooks = []HookContribution{{Event: EventVMBeforeStart, Blocking: tc.blocking, OnFailure: tc.policy}}
		mgr, err := NewManager(ManagerOptions{DataRoot: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		reg := mgr.Registry()
		notices := 0
		mgr.Broker().SetNotifier(func(id, title, body string) {
			if id == m.ID && strings.Contains(title, EventVMBeforeStart) && body != "" {
				notices++
			}
		})
		def := PluginDef{Manifest: m, Desired: true, Activate: mgr.buildSidecarActivator(m, "missing-sidecar-for-policy-test")}
		if err := reg.Register(def); err != nil {
			t.Fatal(err)
		}
		reg.Reconcile(context.Background())
		bus := reg.Hooks()
		handlers := bus.snapshot(EventVMBeforeStart)
		if len(handlers) != 1 || !handlers[0].BlockingAllowed || handlers[0].Blocking != tc.blocking {
			t.Fatalf("wiring: %+v", handlers)
		}
		_, err = bus.DispatchBeforeStart(context.Background(), BeforeStartPayload{})
		if (err != nil) != tc.block || notices != 1 {
			t.Fatalf("policy %+v: %v notices=%d", tc, err, notices)
		}
		handlers[0].Handler = func(context.Context, any) (any, error) { return StartIntent{BlockReason: "policy"}, nil }
		intents, err := bus.DispatchBeforeStart(context.Background(), BeforeStartPayload{})
		if (err != nil) != tc.blocking || (!tc.blocking && (len(intents) != 1 || intents[0].BlockReason != "")) {
			t.Fatalf("veto %+v: %+v %v", tc, intents, err)
		}
		mgr.Close()
	}
}

func TestHookFailureNotificationsAndDecay(t *testing.T) {
	count := 0
	reg := NewRegistry(func(source, line string) {
		if source == "plugin.hook.warning" && strings.Contains(line, EventVMBeforeStart) {
			count++
		}
	})
	m := launchManifest()
	if err := reg.Register(PluginDef{Manifest: m, Desired: true}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	defer reg.DisposeAll()
	h := &HookRegistration{PluginID: m.ID, Event: EventVMBeforeStart, Handler: func(ctx context.Context, _ any) (any, error) { <-ctx.Done(); return nil, ctx.Err() }}
	for i := 1; i <= 3; i++ {
		_, err := reg.Hooks().invokeWithTimeout(context.Background(), h, nil, time.Millisecond)
		if err == nil || count != i || (reg.StateOf(m.ID) == StateDegraded) != (i == 3) {
			t.Fatalf("failure %d: state %s notifications %d", i, reg.StateOf(m.ID), count)
		}
	}
}

func TestVMEventPayloadPermissions(t *testing.T) {
	for _, tc := range []struct {
		perms, approved []string
		dir, addr       string
	}{
		{nil, nil, "", ""},
		{[]string{"fs:vm_dir", "qmp:write"}, nil, "", ""},
		{[]string{"fs:vm_dir"}, []string{"fs:vm_dir"}, "private", ""},
		{[]string{"qmp:write"}, []string{"qmp:write"}, "", "control"},
	} {
		reg := NewRegistry(nil)
		m := launchManifest()
		m.Permissions = tc.perms
		seen := make(chan VMEventPayload, 2)
		if err := reg.Register(PluginDef{Manifest: m, ApprovedPermissions: tc.approved, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			for _, ev := range []string{EventVMAfterStart, EventVMBeforeStop} {
				reg.Hooks().Subscribe(sc, HookRegistration{Event: ev, Handler: func(_ context.Context, p any) (any, error) { seen <- p.(VMEventPayload); return nil, nil }})
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		reg.Reconcile(context.Background())
		payload := VMEventPayload{VMName: "vm", VMDir: "private", QMPAddr: "control", Extra: map[string]any{"socket": "control"}}
		reg.Hooks().DispatchObserve(EventVMAfterStart, payload)
		reg.Hooks().DispatchBeforeStop(context.Background(), payload)
		for range 2 {
			select {
			case got := <-seen:
				if got.VMName != "vm" || got.VMDir != tc.dir || got.QMPAddr != tc.addr || got.Extra != nil {
					t.Fatalf("permissions %+v got %+v", tc, got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing event")
			}
		}
		reg.DisposeAll()
	}
}

func TestSlidingCrashWindow(t *testing.T) {
	now := time.Unix(1234, 0)
	s := NewSidecarSupervisor(SidecarOptions{Now: func() time.Time { return now }})
	crash := func(after time.Duration, want int) {
		now = now.Add(after)
		s.cur = &sidecarInstance{}
		s.onInstanceExit(s.cur, errors.New("crash"))
		if len(s.crashes) != want {
			t.Fatalf("at %s got %d crashes, want %d", now, len(s.crashes), want)
		}
	}
	crash(0, 1)
	crash(24*time.Hour, 1)
	crash(time.Minute, 2)
	crash(9*time.Minute, 2)
	crash(time.Second, 3)
	if err := s.EnsureStarted(context.Background()); err == nil || !strings.Contains(err.Error(), "circuit-broken") {
		t.Fatalf("breaker: %v", err)
	}
	now = now.Add(crashWindow)
	if s.recentCrashes(now, false) != 0 {
		t.Fatal("expired crashes retained")
	}
}
