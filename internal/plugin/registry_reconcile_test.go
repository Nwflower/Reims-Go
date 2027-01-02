package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestManagerCloseWaitsForActivationAndDisposal(t *testing.T) {
	r := NewRegistry(nil)
	m := &Manager{registry: r}
	activating, releaseActivation := make(chan struct{}), make(chan struct{})
	disposing, releaseDisposal := make(chan struct{}), make(chan struct{})
	finishB := sync.OnceFunc(func() { close(releaseActivation) })
	finishA := sync.OnceFunc(func() { close(releaseDisposal) })
	defer finishA()
	defer finishB()
	if err := r.Register(PluginDef{Manifest: Manifest{ID: "a"}, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
		sc.OnDispose(func() { close(disposing); <-releaseDisposal })
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	r.Reconcile(t.Context())
	if err := r.Register(PluginDef{Manifest: Manifest{ID: "b"}, Desired: true, Activate: func(context.Context, *Scope) error {
		close(activating)
		<-releaseActivation
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	go r.Reconcile(t.Context())
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	wait(activating, "B activation")
	started, closed := make(chan struct{}), make(chan struct{})
	go func() { close(started); m.Close(); close(closed) }()
	wait(started, "shutdown")
	assertWaiting := func(stage string) {
		t.Helper()
		select {
		case <-closed:
			t.Fatalf("Close returned during %s", stage)
		case <-time.After(50 * time.Millisecond):
		}
		m.mu.RLock()
		defer m.mu.RUnlock()
		if m.closed {
			t.Fatalf("closed flag set during %s", stage)
		}
	}
	assertWaiting("B activation")
	if !r.IsActive("a") {
		t.Fatal("A unloaded during B activation")
	}
	finishB()
	wait(disposing, "A cleanup")
	assertWaiting("A cleanup")
	finishA()
	wait(closed, "shutdown completion")
	if !m.closed || r.IsActive("a") || r.IsActive("b") {
		t.Fatal("incomplete shutdown")
	}
}

func TestReconcileSelfRegistration(t *testing.T) {
	r := NewRegistry(nil)
	calls := 0
	d := PluginDef{Manifest: Manifest{ID: "self"}, Desired: true}
	d.Activate = func(context.Context, *Scope) error {
		calls++
		if calls > 1 {
			return errors.New("unnecessary activation retry")
		}
		return r.Register(d)
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	r.Reconcile(t.Context())
	if !r.IsActive("self") || calls != 1 || r.entries["self"].defGen != 1 {
		t.Fatalf("calls=%d state=%s", calls, r.StateOf("self"))
	}
}

func TestReconcileSupersededActivation(t *testing.T) {
	for _, oldErr := range []error{nil, errors.New("old failure")} {
		t.Run(fmt.Sprint(oldErr), func(t *testing.T) {
			r := NewRegistry(nil)
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			var activated, disposed bool
			d := PluginDef{Manifest: Manifest{ID: "replaced"}, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
				sc.OnDispose(func() { disposed = true })
				close(entered)
				<-release
				return oldErr
			}}
			if err := r.Register(d); err != nil {
				t.Fatal(err)
			}
			go func() { r.Reconcile(t.Context()); close(done) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("old activation stuck")
			}
			d.Activate = func(context.Context, *Scope) error { activated = true; return nil }
			if err := r.Register(d); err != nil {
				t.Fatal(err)
			}
			resume()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("reconciliation stuck")
			}
			e := r.entries["replaced"]
			if !disposed || !activated || !r.IsActive("replaced") || e.defGen != 2 || e.errMsg != "" || e.state != StateActive {
				t.Fatalf("disposed=%t activated=%t generation=%d state=%s error=%s", disposed, activated, e.defGen, e.state, e.errMsg)
			}
		})
	}
}

func TestReconcileDrainsReentrantDisposeAll(t *testing.T) {
	for _, stopAt := range []int{1, 32} {
		t.Run(fmt.Sprintf("pass%d", stopAt), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := NewRegistry(nil)
			cleaned := false
			if err := r.Register(PluginDef{Manifest: Manifest{ID: "A"}, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
				sc.OnDispose(func() { cleaned = true })
				return nil
			}}); err != nil {
				t.Fatal(err)
			}
			r.Reconcile(ctx)
			if !r.IsActive("A") {
				t.Fatal("A never activated")
			}

			calls := 0
			b := PluginDef{Manifest: Manifest{ID: "B"}, Desired: true}
			b.Activate = func(context.Context, *Scope) error {
				calls++
				if calls == stopAt {
					r.DisposeAll()
					if stopAt == 1 {
						cancel()
					}
					return nil
				}
				b.Manifest.Version = fmt.Sprintf("1.0.%d", calls)
				return r.Register(b)
			}
			if err := r.Register(b); err != nil {
				t.Fatal(err)
			}
			r.Reconcile(ctx)
			if calls != stopAt || !cleaned || r.IsActive("A") || r.IsActive("B") || r.disposePending {
				t.Fatalf("calls=%d cleaned=%t A=%s B=%s pending=%t", calls, cleaned, r.StateOf("A"), r.StateOf("B"), r.disposePending)
			}
		})
	}
}

func TestReconcileLimitLoggerCanDisposeAll(t *testing.T) {
	var r *Registry
	logged := false
	r = NewRegistry(func(source, line string) {
		if source == "plugin" && line == "reconciliation stopped after 32 passes: definitions keep changing" {
			r.DisposeAll()
			logged = true
		}
	})
	if err := r.Register(PluginDef{Manifest: Manifest{ID: "active"}, Desired: true}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	d := PluginDef{Manifest: Manifest{ID: "churn"}, Desired: true}
	d.Activate = func(context.Context, *Scope) error {
		calls++
		d.Manifest.Version = fmt.Sprintf("1.0.%d", calls)
		return r.Register(d)
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { r.Reconcile(t.Context()); close(done) }()
	select {
	case <-done:
		if calls != 32 || !logged || r.IsActive("active") {
			t.Fatalf("calls=%d logged=%t active=%t", calls, logged, r.IsActive("active"))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("diagnostic logger deadlocked in DisposeAll")
	}
}

func TestReconcileDefinitionChurn(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		r := NewRegistry(nil)
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		d := PluginDef{Manifest: Manifest{ID: "churn"}, Desired: true}
		d.Activate = func(context.Context, *Scope) error {
			calls++
			if calls > 64 {
				return errors.New("unbounded retries")
			}
			if cancelFirst {
				cancel()
			}
			d.Manifest.Version = fmt.Sprintf("1.0.%d", calls)
			return r.Register(d)
		}
		if err := r.Register(d); err != nil {
			cancel()
			t.Fatal(err)
		}
		r.Reconcile(ctx)
		cancel()
		if calls == 0 || calls > 64 || (cancelFirst && calls != 1) || r.IsActive("churn") {
			t.Fatalf("cancel=%t calls=%d", cancelFirst, calls)
		}
		r.DisposeAll()
	}
}

func TestReconcileAlternatingServiceVersions(t *testing.T) {
	const n = 200
	r := NewRegistry(nil)
	matches := 0
	r.matchVersion = func(version, expr string) bool { matches++; return MatchesRange(version, expr) }
	for i := range n {
		id := fmt.Sprint(i)
		m := Manifest{ID: id}
		if i > 0 {
			m.Requires = []ServiceRequirement{{Service: fmt.Sprint(i - 1)}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			sc.Provide(id, "1.0.0", id)
			sc.Provide("shared", fmt.Sprintf("%d.0.0", 1+i%2), id)
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		consumer := Manifest{ID: "c" + id, Requires: []ServiceRequirement{{Service: "shared", Version: fmt.Sprintf(">=%d.0.0", i+3)}}}
		if err := r.Register(PluginDef{Manifest: consumer, Desired: true}); err != nil {
			t.Fatal(err)
		}
	}
	r.Reconcile(t.Context())
	if !r.IsActive("199") || matches < 2*n || matches > 4*n {
		t.Fatalf("version checks=%d for %d consumers", matches, n)
	}
	for i := range n {
		if r.StateOf(fmt.Sprint("c", i)) != StatePending {
			t.Fatalf("consumer %d unexpectedly satisfied", i)
		}
	}
	t.Logf("%d version checks for %d alternating providers and %d unsatisfied ranges", matches, n, n)
}

func TestReconcileWaveOrdering(t *testing.T) {
	r := NewRegistry(nil)
	var opened, closed, builtin, external, ids []string
	for i := range 100 {
		id := fmt.Sprintf("test.shared.%d", i)
		source := SourceLocal
		if i%2 == 0 {
			source = SourceBuiltin
			builtin = append(builtin, id)
		} else {
			external = append(external, id)
		}
		ids = append(ids, id)
		if err := r.Register(PluginDef{Manifest: Manifest{ID: id}, Source: source, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			opened = append(opened, id)
			sc.OnDispose(func() { closed = append(closed, id) })
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	r.Reconcile(t.Context())
	r.DisposeAll()
	slices.Sort(builtin)
	slices.Sort(external)
	slices.Sort(ids)
	slices.Reverse(ids)
	if !slices.Equal(opened, append(builtin, external...)) || !slices.Equal(closed, ids) {
		t.Fatalf("wave order: opened %v, closed %v", opened, closed)
	}
}

func TestReconcileActiveCycleAndOverride(t *testing.T) {
	r := NewRegistry(nil)
	var closed []string
	// A later publisher replaces the seed, creating a live cycle a <-> b.
	for _, id := range []string{"seed", "a", "b", "waiting"} {
		m := Manifest{ID: id}
		switch id {
		case "a":
			m.Requires = []ServiceRequirement{{Service: "shared"}}
		case "b":
			m.Requires = []ServiceRequirement{{Service: "a"}}
		case "waiting":
			m.Requires = []ServiceRequirement{{Service: "shared", Version: "^1.0.0"}, {Service: "b"}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			sc.OnDispose(func() { closed = append(closed, id) })
			sc.Provide(id, "1.0.0", id)
			if id == "seed" {
				sc.Provide("shared", "1.0.0", id)
			}
			if id == "b" {
				sc.Provide("shared", "2.0.0", id)
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	r.Reconcile(t.Context())
	if !r.IsActive("b") || r.StateOf("waiting") != StatePending {
		t.Fatal("stale version satisfied a requirement")
	}
	if err := r.SetDesired(t.Context(), "a", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(closed, []string{"b", "a"}) {
		t.Fatalf("cycle disposal: %v", closed)
	}
}

func TestReconcileRechecksBeforeActivation(t *testing.T) {
	for _, change := range []string{"failed", "approval", "disabled", "requires", "disposeAll"} {
		t.Run(change, func(t *testing.T) {
			r := NewRegistry(nil)
			called := false
			target := PluginDef{Manifest: Manifest{ID: "z.target", Requires: []ServiceRequirement{{Service: "ready"}}}, Desired: true, Activate: func(context.Context, *Scope) error {
				called = true
				return nil
			}}
			if err := r.Register(target); err != nil {
				t.Fatal(err)
			}
			trigger := PluginDef{Manifest: Manifest{ID: "a.trigger"}, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
				sc.Provide("ready", "1.0.0", true)
				switch change {
				case "failed":
					r.MarkFailed("z.target", "broken")
					return nil
				case "approval":
					target.NeedsApproval = true
				case "disabled":
					target.Desired = false
				case "requires":
					target.Manifest.Requires = []ServiceRequirement{{Service: "missing"}}
				case "disposeAll":
					r.DisposeAll()
					return nil
				}
				return r.Register(target)
			}}
			if err := r.Register(trigger); err != nil {
				t.Fatal(err)
			}
			r.Reconcile(t.Context())
			if called || r.IsActive("z.target") {
				t.Fatal("ineligible target activated")
			}
			if change == "failed" && (r.StateOf("z.target") != StateFailed || r.entries["z.target"].errMsg != "broken") {
				t.Fatal("failure overwritten")
			}
			if change == "disposeAll" && r.IsActive("a.trigger") {
				t.Fatal("shutdown resurrected trigger")
			}
		})
	}
}

func TestReconcileRechecksSameWaveAndNewRegistrations(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Register(PluginDef{Manifest: Manifest{ID: "a"}, Desired: true, Activate: func(context.Context, *Scope) error {
		r.MarkFailed("b", "failed during wave")
		return r.Register(PluginDef{Manifest: Manifest{ID: "c"}, Desired: true})
	}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(PluginDef{Manifest: Manifest{ID: "b"}, Desired: true}); err != nil {
		t.Fatal(err)
	}
	r.Reconcile(t.Context())
	if r.StateOf("b") != StateFailed || !r.IsActive("c") {
		t.Fatal("stale activation wave")
	}
}

func TestReconcileDisposerCascadeFixedPoint(t *testing.T) {
	r := NewRegistry(nil)
	for _, id := range []string{"trigger", "provider", "consumer", "leaf"} {
		m := Manifest{ID: id, Provides: []ServiceProvision{{Service: id}}}
		switch id {
		case "consumer":
			m.Requires = []ServiceRequirement{{Service: "provider"}}
		case "leaf":
			m.Requires = []ServiceRequirement{{Service: "consumer"}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			if id == "trigger" {
				sc.OnDispose(func() { r.MarkFailed("provider", "unloaded by trigger") })
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	r.Reconcile(t.Context())
	if !r.IsActive("leaf") {
		t.Fatal("incomplete startup")
	}
	if err := r.SetDesired(t.Context(), "trigger", false); err != nil {
		t.Fatal(err)
	}
	if r.StateOf("provider") != StateFailed || r.StateOf("consumer") != StatePending || r.StateOf("leaf") != StatePending {
		t.Fatal("partial cascade")
	}
}

func TestReconcileRepeatedDynamicProviders(t *testing.T) {
	r := NewRegistry(nil)
	for i := range 200 {
		id := fmt.Sprint(i)
		m := Manifest{ID: id}
		if i > 0 {
			m.Requires = []ServiceRequirement{{Service: fmt.Sprint(i - 1)}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			sc.Provide(id, "1.0.0", id)
			sc.Provide("shared", "1.0.0", id)
			if i > 0 {
				r.mu.RLock()
				_, changed := r.changedServices["shared"]
				r.mu.RUnlock()
				if changed {
					t.Error("same-version override requeued shared consumers")
				}
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		consumer := Manifest{ID: "c" + id, Requires: []ServiceRequirement{{Service: "shared"}, {Service: "199"}}}
		if err := r.Register(PluginDef{Manifest: consumer, Desired: true}); err != nil {
			t.Fatal(err)
		}
	}
	r.Reconcile(t.Context())
	if value, _ := r.LookupService("shared"); value != "199" {
		t.Fatalf("last publisher=%v", value)
	}
	for i := range 200 {
		if !r.IsActive(fmt.Sprint("c", i)) {
			t.Fatalf("missing consumer %d", i)
		}
	}
}

func BenchmarkReconcileChain200(b *testing.B) {
	r := NewRegistry(nil)
	for i := range 200 {
		id := fmt.Sprintf("chain.%03d", i)
		m := Manifest{ID: id, Provides: []ServiceProvision{{Service: id}}}
		if i > 0 {
			m.Requires = []ServiceRequirement{{Service: fmt.Sprintf("chain.%03d", i-1)}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		r.Reconcile(b.Context())
		if !r.IsActive("chain.199") {
			b.Fatal("incomplete chain")
		}
		if err := r.SetDesired(b.Context(), "chain.000", false); err != nil {
			b.Fatal(err)
		}
		if r.IsActive("chain.199") {
			b.Fatal("incomplete shutdown")
		}
		r.entries["chain.000"].def.Desired = true
	}
}

func TestReconcileUnmetDependencies(t *testing.T) {
	r := NewRegistry(nil)
	for id, req := range map[string]string{
		"a": "b", "b": "a", "missing": "absent", "disabled": "", "consumer": "disabled",
		"bad": "", "rollback": "bad", "downstream": "rollback", "approval": "", "waiting": "approval",
	} {
		m := Manifest{ID: id, Provides: []ServiceProvision{{Service: id}}}
		if req != "" {
			m.Requires = []ServiceRequirement{{Service: req}}
		}
		d := PluginDef{Manifest: m, Desired: id != "disabled", NeedsApproval: id == "approval"}
		if id == "bad" {
			d.Activate = func(context.Context, *Scope) error { return errors.New("failed provider") }
		}
		if err := r.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() { r.Reconcile(t.Context()) })
	}
	group.Wait()
	for _, id := range []string{"a", "b", "missing", "consumer", "rollback", "downstream", "waiting"} {
		if state := r.StateOf(id); state != StatePending {
			t.Errorf("%s = %s, want pending", id, state)
		}
	}
	if r.StateOf("disabled") != StateOff || r.IsActive("approval") || r.StateOf("bad") != StateFailed || r.entries["bad"].errMsg != "failed provider" {
		t.Fatal("lost disabled, approval or failure state")
	}
}

func TestReconcileConcurrentDesired(t *testing.T) {
	r := NewRegistry(nil)
	for _, id := range []string{"provider", "user"} {
		m := Manifest{ID: id}
		if id == "user" {
			m.Requires = []ServiceRequirement{{Service: "dynamic", Version: "^1.0.0"}}
		}
		if err := r.Register(PluginDef{Manifest: m, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			if sc.PluginID() == "provider" {
				sc.Provide("dynamic", "1.2.0", true)
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	var group sync.WaitGroup
	for i := range 32 {
		group.Go(func() {
			if err := r.SetDesired(t.Context(), "provider", i%2 == 0); err != nil {
				t.Error(err)
			}
			r.Reconcile(t.Context())
		})
	}
	group.Wait()
	if err := r.SetDesired(t.Context(), "provider", true); err != nil || !r.IsActive("user") {
		t.Fatalf("failed to converge: %v", err)
	}
}
