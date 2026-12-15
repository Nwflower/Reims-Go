package plugin

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Reconcile brings active plugins into convergence with desired state and
// service dependency graph using close-then-open fixed-point iteration.
func (r *Registry) Reconcile(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.reconcileMu.Lock()
	defer r.reconcileMu.Unlock()

	// Dispose leaves first (plugins that no other active plugin depends on) so
	// dependent consumers always unload before their service providers.
	for {
		var toDispose []*pluginEntry
		r.mu.RLock()
		requiredBy := make(map[string][]*pluginEntry)
		scheduled := make(map[string]bool)
		var allDue []*pluginEntry
		for id, e := range r.entries {
			if e.scope == nil {
				continue
			}
			if !e.def.Desired || !r.requirementsSatisfiedLocked(e.def.Manifest.Requires) {
				allDue = append(allDue, e)
				scheduled[id] = true
			}
			for _, req := range e.def.Manifest.Requires {
				if req.Optional {
					continue
				}
				if svc, ok := r.services[req.Service]; ok && svc.pluginID != id {
					requiredBy[svc.pluginID] = append(requiredBy[svc.pluginID], e)
				}
			}
		}
		// A provider scheduled to close still publishes its service. Include
		// its required consumers before selecting leaves, even when their
		// requirements are currently satisfied.
		for i := 0; i < len(allDue); i++ {
			for _, consumer := range requiredBy[allDue[i].def.Manifest.ID] {
				id := consumer.def.Manifest.ID
				if !scheduled[id] {
					scheduled[id] = true
					allDue = append(allDue, consumer)
				}
			}
		}
		for _, e := range allDue {
			if len(requiredBy[e.def.Manifest.ID]) == 0 {
				toDispose = append(toDispose, e)
			}
		}
		// Break cycles if every due plugin is mutually depended upon.
		if len(toDispose) == 0 && len(allDue) > 0 {
			toDispose = allDue
		}
		r.mu.RUnlock()
		if len(toDispose) == 0 {
			break
		}
		// Deterministic reverse-ID order within the same topological wave.
		sort.Slice(toDispose, func(i, j int) bool {
			return toDispose[i].def.Manifest.ID > toDispose[j].def.Manifest.ID
		})
		for _, e := range toDispose {
			r.disposeEntry(e)
		}
	}

	// Activate desired plugins whose pluginApi and required services are satisfied.
	for {
		var candidates []*pluginEntry
		r.mu.RLock()
		for _, e := range r.entries {
			if !e.def.Desired || e.scope != nil || e.state == StateFailed {
				continue
			}
			if e.def.NeedsApproval {
				continue
			}
			if r.requirementsSatisfiedLocked(e.def.Manifest.Requires) {
				candidates = append(candidates, e)
			}
		}
		r.mu.RUnlock()
		if len(candidates) == 0 {
			break
		}
		// Builtins activate before external plugins; tie-break by ID.
		sort.Slice(candidates, func(i, j int) bool {
			bi := candidates[i].def.Source == SourceBuiltin
			bj := candidates[j].def.Source == SourceBuiltin
			if bi != bj {
				return bi
			}
			return candidates[i].def.Manifest.ID < candidates[j].def.Manifest.ID
		})
		progressed := false
		for _, e := range candidates {
			if r.activateEntry(ctx, e) {
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}

	// Mark desired plugins still waiting on unmet dependencies as pending.
	r.mu.Lock()
	for _, e := range r.entries {
		if e.def.Desired && e.scope == nil && e.state != StateFailed {
			if !e.def.NeedsApproval && !r.requirementsSatisfiedLocked(e.def.Manifest.Requires) {
				e.state = StatePending
			} else if !e.def.Desired {
				e.state = StateOff
			}
		}
	}
	r.mu.Unlock()

	r.notifyChange()
}

func (r *Registry) requirementsSatisfiedLocked(reqs []ServiceRequirement) bool {
	for _, req := range reqs {
		if req.Optional {
			continue
		}
		svc, ok := r.services[req.Service]
		if !ok {
			return false
		}
		if req.Version != "" && !MatchesRange(svc.version, req.Version) {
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

func (r *Registry) activateEntry(ctx context.Context, e *pluginEntry) bool {
	id := e.def.Manifest.ID
	// Check pluginApi compatibility before activating (§4.1).
	if reqAPI := strings.TrimSpace(e.def.Manifest.Engines.PluginAPI); reqAPI != "" {
		if !MatchesRange(PluginAPIVersion, reqAPI) {
			r.mu.Lock()
			e.state = StateFailed
			e.errMsg = fmt.Sprintf("incompatible pluginApi: requires %s, host provides %s", reqAPI, PluginAPIVersion)
			e.updatedAt = time.Now()
			r.mu.Unlock()
			r.logf("plugin", "%s failed: %s", id, e.errMsg)
			return false
		}
	}

	sc := newScope(id, r)
	r.setActivating(id, true)
	var activateErr error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				activateErr = fmt.Errorf("panic during activation: %v", rec)
			}
		}()
		r.registerManifestContributions(sc, e.def.Manifest)
		if e.def.Activate != nil {
			activateErr = e.def.Activate(ctx, sc)
		}
	}()
	if activateErr != nil {
		sc.Dispose()
		r.mu.Lock()
		e.activating = false
		e.state = StateFailed
		e.errMsg = activateErr.Error()
		e.scope = nil
		e.updatedAt = time.Now()
		r.mu.Unlock()
		r.logf("plugin", "%s activation failed (rolled back): %v", id, activateErr)
		return false
	}
	r.mu.Lock()
	e.activating = false
	e.scope = sc
	e.state = StateActive
	e.errMsg = ""
	e.degradedReason = ""
	e.consecutiveErrs = 0
	e.updatedAt = time.Now()
	r.mu.Unlock()
	return true
}

func (r *Registry) registerManifestContributions(sc *Scope, m Manifest) {
	pid := m.ID
	for _, th := range m.Contributes.Themes {
		th.PluginID = pid
		r.RegisterTheme(sc, th)
	}
	for _, us := range m.Contributes.UIScripts {
		us.PluginID = pid
		r.RegisterUIScript(sc, us)
	}
	for _, lc := range m.Contributes.Locales {
		lc.PluginID = pid
		r.RegisterLocale(sc, lc)
	}
	for _, flt := range m.Contributes.InputFilters {
		flt.PluginID = pid
		r.RegisterInputFilter(sc, flt)
	}
	for _, tpl := range m.Contributes.VMTemplates {
		tpl.PluginID = pid
		r.RegisterVMTemplate(sc, tpl)
	}
	for _, rs := range m.Contributes.RuntimeSources {
		rs.PluginID = pid
		r.RegisterRuntimeSource(sc, rs)
	}
	for _, rk := range m.Contributes.RuntimeKinds {
		rk.PluginID = pid
		r.RegisterRuntimeKind(sc, rk)
	}
	for _, menu := range m.Contributes.Menus {
		menu.PluginID = pid
		r.RegisterMenu(sc, menu)
	}
	for _, card := range m.Contributes.VMCards {
		card.PluginID = pid
		r.RegisterVMCard(sc, card)
	}
	for _, sp := range m.Contributes.SettingsPages {
		sp.PluginID = pid
		r.RegisterSettingsPage(sc, sp)
	}
	for _, si := range m.Contributes.StatusItems {
		si.PluginID = pid
		r.RegisterStatusItem(sc, si)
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
