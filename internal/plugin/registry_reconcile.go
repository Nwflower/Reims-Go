package plugin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin/internal/topology"
)

// Reconcile closes consumers first, then opens providers first. Callbacks run
// without mu held. reconcileMu serializes the two graphs across passes.
func (r *Registry) Reconcile(ctx context.Context) {
	r.reconcile(ctx, false)
}

func (r *Registry) reconcile(ctx context.Context, shutdown bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.reconcileMu.Lock()
	r.mu.Lock()
	r.reconcileOwner = currentOwner()
	// Bound definition churn from callbacks even without a context deadline.
	const maxPasses = 32
	for pass := 1; ; pass++ {
		if shutdown {
			r.disableAllLocked()
		}
		r.reconcileAgain, r.disposePending = false, false
		r.mu.Unlock()
		// Rebuild only at a fixed-point boundary. An unload callback can
		// withdraw a service from outside the original dependency closure.
		for r.disposeDue() {
		}
		if !shutdown && ctx.Err() == nil {
			r.activateReady(ctx)
		}
		r.mu.Lock()
		if !r.reconcileAgain && !r.disposePending {
			r.mu.Unlock()
			r.notifyChange()
			r.mu.Lock()
		}
		// Pending teardown gets a disposal-only pass even after cancellation or exhaustion.
		shutdown = shutdown || r.disposePending
		if !r.disposePending && (!r.reconcileAgain || ctx.Err() != nil || pass >= maxPasses) {
			break
		}
	}
	stalled := r.reconcileAgain && ctx.Err() == nil
	r.reconcileOwner = 0
	r.mu.Unlock()
	r.reconcileMu.Unlock()
	if stalled {
		r.logf("plugin", "reconciliation stopped after %d passes: definitions keep changing", maxPasses)
	}
}

// A wave is ordered by immutable snapshot keys, never by reading a definition
// concurrently with Register. Activation prefixes the ID with the source rank.
type waveEntry struct {
	key   string
	entry *pluginEntry
}

func (r *Registry) disposeDue() bool {
	r.mu.RLock()
	graph := topology.New()
	active := make(map[string]*pluginEntry)
	var seeds []string
	for id, e := range r.entries {
		if e.scope == nil {
			continue
		}
		active[id] = e
		if !e.def.Desired || !r.requirementsSatisfiedLocked(e.def.Manifest.Requires) {
			seeds = append(seeds, id)
		}
		for _, req := range e.def.Manifest.Requires {
			if svc, ok := r.services[req.Service]; !req.Optional && ok && svc.pluginID != id {
				graph.Require(id, svc.pluginID)
			}
		}
	}
	r.mu.RUnlock()
	for _, id := range graph.DisposalOrder(seeds) {
		r.disposeEntry(active[id])
	}
	return len(seeds) > 0
}

type activationNode struct {
	item    waveEntry
	missing int
}

// Index only unmet edges. Once a requirement matches, remove its entire
// bucket. Replacing an already available service never walks its consumers.
// A previously satisfied requirement can become invalid before activation,
// so the authoritative check below re-indexes any newly unmet edges.
type serviceWaiters map[string]*serviceWait
type serviceWait struct {
	versions map[string][]*activationNode
	checked  map[string]bool
}

func (r *Registry) eligibleLocked(e *pluginEntry) bool {
	return e.def.Desired && e.scope == nil && e.state != StateFailed && !e.def.NeedsApproval
}

func (r *Registry) readyLocked(node *activationNode, waiters serviceWaiters) bool {
	e := node.item.entry
	if !r.eligibleLocked(e) {
		return false
	}
	for _, req := range e.def.Manifest.Requires {
		if req.Optional || r.serviceMatchesLocked(req.Service, req.Version) {
			continue
		}
		w := waiters[req.Service]
		if w == nil {
			w = &serviceWait{versions: make(map[string][]*activationNode), checked: make(map[string]bool)}
			waiters[req.Service] = w
		}
		// A new range may match a previously rejected publication.
		if w.versions[req.Version] == nil {
			clear(w.checked)
		}
		w.versions[req.Version] = append(w.versions[req.Version], node)
		node.missing++
	}
	return node.missing == 0
}

func (r *Registry) activateReady(ctx context.Context) {
	waiters := make(serviceWaiters)
	var wave []waveEntry
	r.mu.Lock()
	r.changedServices = make(map[string]struct{})
	for id, e := range r.entries {
		if !r.eligibleLocked(e) {
			continue
		}
		rank := "1"
		if e.def.Source == SourceBuiltin {
			rank = "0"
		}
		node := &activationNode{item: waveEntry{rank + id, e}}
		if r.readyLocked(node, waiters) {
			wave = append(wave, node.item)
		}
	}
	r.mu.Unlock()

	for len(wave) > 0 {
		topology.Order(wave, func(item waveEntry) string { return item.key })
		for _, item := range wave {
			r.activateEntry(ctx, item, waiters)
		}
		wave = wave[:0]
		// Observe final publications only, after overrides and rollback.
		r.mu.Lock()
		for name := range r.changedServices {
			w, svc := waiters[name], r.services[name]
			if w == nil || svc.pluginID == "" || w.checked[svc.version] {
				continue
			}
			w.checked[svc.version] = true
			for version, nodes := range w.versions {
				if !r.serviceMatchesLocked(name, version) {
					continue
				}
				delete(w.versions, version)
				for _, node := range nodes {
					node.missing--
					if node.missing == 0 {
						wave = append(wave, node.item)
					}
				}
			}
			if len(w.versions) == 0 {
				delete(waiters, name)
			}
		}
		if len(r.changedServices) > 0 {
			r.changedServices = make(map[string]struct{})
		}
		r.mu.Unlock()
	}

	r.mu.Lock()
	r.changedServices = nil
	for _, e := range r.entries {
		if r.eligibleLocked(e) && !r.requirementsSatisfiedLocked(e.def.Manifest.Requires) {
			e.state = StatePending
		}
	}
	r.mu.Unlock()
}

func (r *Registry) serviceMatchesLocked(name, version string) bool {
	svc, ok := r.services[name]
	return ok && (version == "" || r.matchVersion(svc.version, version))
}

func (r *Registry) requirementsSatisfiedLocked(reqs []ServiceRequirement) bool {
	for _, req := range reqs {
		if !req.Optional && !r.serviceMatchesLocked(req.Service, req.Version) {
			return false
		}
	}
	return true
}

func (r *Registry) disposeEntry(e *pluginEntry) {
	r.mu.Lock()
	sc := e.scope
	e.scope = nil
	if e.state != StateFailed {
		if e.def.Desired {
			e.state = StatePending
		} else {
			e.state = StateOff
			e.errMsg = ""
			e.degradedReason = ""
		}
	}
	e.updatedAt = time.Now()
	r.mu.Unlock()

	if sc != nil {
		sc.Dispose()
	}
}

func (r *Registry) activateEntry(ctx context.Context, item waveEntry, waiters serviceWaiters) {
	e := item.entry
	r.mu.Lock()
	if !r.readyLocked(&activationNode{item: item}, waiters) {
		r.mu.Unlock()
		return
	}
	manifest, activate := e.def.Manifest, e.def.Activate
	id := manifest.ID
	if reqAPI := strings.TrimSpace(manifest.Engines.PluginAPI); reqAPI != "" && !MatchesRange(PluginAPIVersion, reqAPI) {
		e.state = StateFailed
		reason := fmt.Sprintf("incompatible pluginApi: requires %s, host provides %s", reqAPI, PluginAPIVersion)
		e.errMsg = reason
		e.updatedAt = time.Now()
		r.mu.Unlock()
		r.logf("plugin", "%s failed: %s", id, reason)
		return
	}
	e.activating = true
	startGen := e.defGen
	r.mu.Unlock()

	sc := newScope(id, r)
	var activateErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				activateErr = fmt.Errorf("panic during activation: %v", rec)
			}
		}()
		r.registerManifestContributions(sc, manifest)
		if activate != nil {
			activateErr = activate(ctx, sc)
		}
	}()
	if activateErr != nil {
		sc.Dispose()
	}
	r.mu.Lock()
	e.activating = false
	if e.defGen != startGen || !r.eligibleLocked(e) {
		r.mu.Unlock()
		sc.Dispose()
		return
	}
	e.updatedAt = time.Now()
	if activateErr != nil {
		e.state, e.errMsg = StateFailed, activateErr.Error()
		r.mu.Unlock()
		r.logf("plugin", "%s activation failed (rolled back): %v", id, activateErr)
		return
	}
	e.scope = sc
	e.state = StateActive
	e.errMsg = ""
	e.degradedReason = ""
	e.consecutiveErrs = 0
	r.mu.Unlock()
}

func (r *Registry) registerManifestContributions(sc *Scope, m Manifest) {
	pid := m.ID
	for _, th := range m.Contributes.Themes {
		th.PluginID = pid
		r.RegisterTheme(sc, th)
	}
	for _, lc := range m.Contributes.Locales {
		lc.PluginID = pid
		r.RegisterLocale(sc, lc)
	}
	for _, flt := range m.Contributes.InputFilters {
		flt.PluginID = pid
		r.RegisterInputFilter(sc, flt)
	}
	for _, rk := range m.Contributes.RuntimeKinds {
		rk.PluginID = pid
		r.RegisterRuntimeKind(sc, rk)
	}
	for _, menu := range m.Contributes.Menus {
		menu.PluginID = pid
		r.RegisterMenu(sc, menu)
	}
	for _, pnl := range m.Contributes.Panels {
		pnl.PluginID = pid
		pnl.Entry = m.l4EntryPath(pnl.Entry)
		r.RegisterPanel(sc, pnl)
	}
	for _, view := range m.Contributes.Views {
		view.PluginID = pid
		view.Entry = m.l4EntryPath(view.Entry)
		r.RegisterView(sc, view)
	}
	for _, src := range m.Contributes.ImageSources {
		src.PluginID = pid
		if strings.TrimSpace(src.Native) == "" {
			src.Entry = m.l4EntryPath(src.Entry)
		}
		r.RegisterImageSource(sc, src)
	}
	for _, ai := range m.Contributes.AutoInstallers {
		ai.PluginID = pid
		r.RegisterAutoInstaller(sc, ai)
	}
	if len(m.Contributes.PortForwards) > 0 {
		r.hooks.Subscribe(sc, HookRegistration{Event: EventVMBeforeStart, Handler: func(context.Context, any) (any, error) {
			return StartIntent{PortForwards: m.Contributes.PortForwards}, nil
		}})
	}
	// Register L1 declarative rule hooks on the hook bus.
	if len(m.Contributes.RuleHooks) > 0 {
		rules := append([]RuleHook(nil), m.Contributes.RuleHooks...)
		r.registerRuleHooks(sc, pid, rules, m.Settings)
	}
	// Register declarative services declared in external Manifest.Provides.
	for _, pr := range m.Provides {
		if pr.Service == "" {
			continue
		}
		if _, exists := r.LookupService(pr.Service); !exists {
			ver := pr.Version
			if ver == "" {
				ver = m.Version
			}
			sc.Provide(pr.Service, ver, pid)
		}
	}
}
