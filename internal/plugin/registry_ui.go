package plugin

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func (r *Registry) RegisterMenu(sc *Scope, m MenuContribution) {
	if !IsDeclaredSlot(m.Slot) {
		return
	}
	m.PluginID = sc.PluginID()
	addScoped(r, sc, &r.menus, m, func(x MenuContribution) bool { return x.PluginID == m.PluginID && x.ID == m.ID }, func() bool {
		return countFunc(r.menus, func(x MenuContribution) bool { return x.Slot == m.Slot }) < DeclaredUISlots[m.Slot]
	})
}

func (r *Registry) Menus(slot string) []MenuContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []MenuContribution
	for _, m := range r.menus {
		if slot == "" || m.Slot == slot {
			out = append(out, m)
		}
	}
	return out
}

func (r *Registry) RegisterVMCard(sc *Scope, c VMCardContribution) {
	c.PluginID = sc.PluginID()
	addScoped(r, sc, &r.vmCards, c, func(x VMCardContribution) bool { return x.PluginID == c.PluginID && x.ID == c.ID }, func() bool { return len(r.vmCards) < DeclaredUISlots["vm.card"] })
}

func (r *Registry) VMCards() []VMCardContribution { return listScoped(r, &r.vmCards) }

func (r *Registry) RegisterSettingsPage(sc *Scope, sp SettingsPageContribution) {
	sp.PluginID = sc.PluginID()
	addScoped(r, sc, &r.settingsPages, sp, func(x SettingsPageContribution) bool { return x.PluginID == sp.PluginID && x.ID == sp.ID }, func() bool { return len(r.settingsPages) < DeclaredUISlots["settings.plugin"] })
}

func (r *Registry) SettingsPages() []SettingsPageContribution { return listScoped(r, &r.settingsPages) }

func (r *Registry) RegisterStatusItem(sc *Scope, si StatusItemContribution) {
	if si.Slot == "" {
		si.Slot = "statusbar.right"
	}
	if !IsDeclaredSlot(si.Slot) {
		return
	}
	si.PluginID = sc.PluginID()
	addScoped(r, sc, &r.statusItems, si, func(x StatusItemContribution) bool { return x.PluginID == si.PluginID && x.ID == si.ID }, func() bool { return len(r.statusItems) < DeclaredUISlots[si.Slot] })
}

func (r *Registry) StatusItems() []StatusItemContribution { return listScoped(r, &r.statusItems) }

func (r *Registry) RegisterPanel(sc *Scope, p PanelContribution) {
	if !IsDeclaredSlot(p.Slot) {
		return
	}
	p.PluginID = sc.PluginID()
	addScoped(r, sc, &r.panels, p, func(x PanelContribution) bool { return x.PluginID == p.PluginID && x.ID == p.ID }, func() bool {
		return countFunc(r.panels, func(x PanelContribution) bool { return x.Slot == p.Slot }) < DeclaredUISlots[p.Slot]
	})
}

func (r *Registry) Panels(slot string) []PanelContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []PanelContribution
	for _, p := range r.panels {
		if slot == "" || p.Slot == slot {
			out = append(out, p)
		}
	}
	return out
}

func (r *Registry) RegisterView(sc *Scope, view ViewContribution) {
	view.ID = strings.TrimSpace(view.ID)
	location, ok := ViewLocationCatalog[view.Location]
	if view.ID == "" || !ok {
		return
	}
	view.PluginID = sc.PluginID()
	same := func(x ViewContribution) bool { return x.PluginID == view.PluginID && x.ID == view.ID }
	addScoped(r, sc, &r.views, view, same, func() bool {
		atLocation := countFunc(r.views, func(x ViewContribution) bool {
			return x.PluginID == view.PluginID && x.Location == view.Location
		})
		return !slices.ContainsFunc(r.views, same) && (location.PerPlugin <= 0 || atLocation < location.PerPlugin)
	})
}

func (r *Registry) Views(location string) []ViewContribution {
	r.mu.RLock()
	out := make([]ViewContribution, 0, len(r.views))
	for _, view := range r.views {
		if location == "" || view.Location == location {
			out = append(out, view)
		}
	}
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Registry) View(pluginID, viewID string) (ViewContribution, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, view := range r.views {
		if view.PluginID == pluginID && view.ID == viewID {
			return view, true
		}
	}
	return ViewContribution{}, false
}

func (r *Registry) RegisterImageSource(sc *Scope, src ImageSourceContribution) {
	src.ID = strings.TrimSpace(src.ID)
	if src.ID == "" {
		return
	}
	src.PluginID = sc.PluginID()
	r.mu.Lock()
	replaced := false
	for i, existing := range r.imageSources {
		if existing.PluginID == src.PluginID && existing.ID == src.ID {
			r.imageSources[i] = src
			replaced = true
			break
		}
	}
	if !replaced {
		r.imageSources = append(r.imageSources, src)
	}
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		kept := r.imageSources[:0]
		for _, item := range r.imageSources {
			if !(item.PluginID == sc.PluginID() && item.ID == src.ID) {
				kept = append(kept, item)
			}
		}
		r.imageSources = kept
		r.mu.Unlock()
	})
}

func (r *Registry) ImageSources() []ImageSourceContribution {
	r.mu.RLock()
	out := make([]ImageSourceContribution, len(r.imageSources))
	copy(out, r.imageSources)
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		ni := strings.TrimSpace(out[i].Native) != ""
		nj := strings.TrimSpace(out[j].Native) != ""
		if ni != nj {
			return ni
		}
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Registry) RegisterAutoInstaller(sc *Scope, ai AutoInstallerContribution) {
	ai.ID = strings.TrimSpace(ai.ID)
	if ai.ID == "" {
		return
	}
	ai.PluginID = sc.PluginID()
	fams := make([]string, 0, len(ai.GuestFamilies))
	for _, f := range ai.GuestFamilies {
		if norm := strings.ToLower(strings.TrimSpace(f)); norm != "" {
			fams = append(fams, norm)
		}
	}
	ai.GuestFamilies = fams
	if strings.TrimSpace(ai.SecretSetting) == "" {
		ai.SecretSetting = "account_password"
	}
	r.mu.Lock()
	replaced := false
	for i, existing := range r.autoInstallers {
		if existing.PluginID == ai.PluginID && existing.ID == ai.ID {
			r.autoInstallers[i] = ai
			replaced = true
			break
		}
	}
	if !replaced {
		r.autoInstallers = append(r.autoInstallers, ai)
	}
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		kept := r.autoInstallers[:0]
		for _, item := range r.autoInstallers {
			if !(item.PluginID == sc.PluginID() && item.ID == ai.ID) {
				kept = append(kept, item)
			}
		}
		r.autoInstallers = kept
		r.mu.Unlock()
	})
}

func (r *Registry) AutoInstallers() []AutoInstallerContribution {
	r.mu.RLock()
	out := make([]AutoInstallerContribution, len(r.autoInstallers))
	builtinSet := make(map[string]bool, len(r.autoInstallers))
	for i, item := range r.autoInstallers {
		cp := item
		cp.GuestFamilies = append([]string(nil), item.GuestFamilies...)
		out[i] = cp
		if e, ok := r.entries[item.PluginID]; ok && e.def.Source == SourceBuiltin {
			builtinSet[item.PluginID] = true
		}
	}
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		bi := builtinSet[out[i].PluginID]
		bj := builtinSet[out[j].PluginID]
		if bi != bj {
			return bi
		}
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Registry) AutoInstallersForFamily(family string) []AutoInstallerContribution {
	want := strings.ToLower(strings.TrimSpace(family))
	all := r.AutoInstallers()
	if want == "" {
		return all
	}
	out := make([]AutoInstallerContribution, 0, len(all))
	for _, item := range all {
		for _, f := range item.GuestFamilies {
			if f == want {
				out = append(out, item)
				break
			}
		}
	}
	return out
}

func (r *Registry) RegisterDiagnostics(sc *Scope, contrib DiagnosticsContribution, collector DiagnosticsCollector) {
	if collector == nil {
		return
	}
	contrib.PluginID = sc.PluginID()
	addScoped(r, sc, &r.diagnostics, RegisteredDiagnostics{Contribution: contrib, Collector: collector}, func(x RegisteredDiagnostics) bool {
		return x.Contribution.PluginID == contrib.PluginID && x.Contribution.ID == contrib.ID
	}, nil)
}

// CollectDiagnostics invokes all registered diagnostics collectors, skipping
// failing ones and applying redactFn to every output field (§4.2, §7.1).
func (r *Registry) CollectDiagnostics(ctx context.Context, vmName string, redactFn func(string) string) []DiagnosticsEntry {
	r.mu.RLock()
	list := append([]RegisteredDiagnostics(nil), r.diagnostics...)
	r.mu.RUnlock()
	if len(list) == 0 {
		return nil
	}
	if redactFn == nil {
		redactFn = func(s string) string { return s }
	}
	var out []DiagnosticsEntry
	for _, item := range list {
		callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		entry, err := item.Collector(callCtx, vmName)
		cancel()
		if err != nil {
			continue
		}
		entry.PluginID = item.Contribution.PluginID
		if entry.Title == "" {
			entry.Title = item.Contribution.Title.Get(string(r.currentLocale()))
		}
		entry.Text = redactFn(entry.Text)
		if len(entry.Data) > 0 {
			entry.Data = redactMap(entry.Data, redactFn)
		}
		out = append(out, entry)
	}
	return out
}

func redactMap(m map[string]any, redactFn func(string) string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch val := v.(type) {
		case string:
			out[k] = redactFn(val)
		case map[string]any:
			out[k] = redactMap(val, redactFn)
		default:
			out[k] = v
		}
	}
	return out
}

// --- Introspection ---

// ActivePluginIDs returns a set of all currently active or degraded plugin IDs.
func (r *Registry) ActivePluginIDs() map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]bool, len(r.entries))
	for id, e := range r.entries {
		if e.scope != nil {
			out[id] = true
		}
	}
	return out
}

// IsActive reports whether pluginID currently has an active scope.
func (r *Registry) IsActive(pluginID string) bool {
	r.mu.RLock()
	e, ok := r.entries[pluginID]
	active := ok && e.scope != nil
	r.mu.RUnlock()
	return active
}

// StateOf returns the current lifecycle state of pluginID.
func (r *Registry) StateOf(pluginID string) State {
	r.mu.RLock()
	e, ok := r.entries[pluginID]
	st := StateOff
	if ok {
		st = e.state
	}
	r.mu.RUnlock()
	return st
}

// Info returns the read-only PluginInfo view for pluginID.
func (r *Registry) Info(pluginID string) (PluginInfo, bool) {
	r.mu.RLock()
	e, ok := r.entries[pluginID]
	checker := r.inUseChecker
	if !ok {
		r.mu.RUnlock()
		return PluginInfo{}, false
	}
	info := r.entryToInfoLocked(e)
	r.mu.RUnlock()
	// System plugins can't be disabled or removed, so "in use" means nothing
	// for them, and the check can be costly (driver VM listing).
	if checker != nil && !info.System {
		if inUse, _, err := checker(pluginID); err != nil || inUse {
			info.InUse = true
		}
	}
	return info, true
}

// ExternalGuestDriverSnapshot returns a map of enabled external plugin ID ->
// declared guest driver IDs strictly from in-memory registry metadata without
// invoking inUseChecker or any sidecar RPC.
func (r *Registry) ExternalGuestDriverSnapshot() map[string][]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string][]string)
	for _, e := range r.entries {
		if e.def.Source == SourceBuiltin || e.def.Source == SourceBundled || !e.def.Desired {
			continue
		}
		gds := e.def.Manifest.Contributes.GuestDrivers
		if len(gds) == 0 {
			continue
		}
		ids := make([]string, 0, len(gds))
		for _, gd := range gds {
			if id := strings.TrimSpace(gd.ID); id != "" {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			out[e.def.Manifest.ID] = ids
		}
	}
	return out
}

// List returns PluginInfo for all registered plugins (builtins first, then sorted by ID).
func (r *Registry) List() []PluginInfo {
	r.mu.RLock()
	checker := r.inUseChecker
	out := make([]PluginInfo, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, r.entryToInfoLocked(e))
	}
	r.mu.RUnlock()

	if checker != nil {
		for i := range out {
			if out[i].System {
				continue
			}
			if inUse, _, err := checker(out[i].ID); err != nil || inUse {
				out[i].InUse = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		bi := out[i].Source == SourceBuiltin
		bj := out[j].Source == SourceBuiltin
		if bi != bj {
			return bi
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ListVisible is List without system plugins. A system plugin is part of the
// host itself (always on, nothing to configure), so plugin lists shown to
// users leave it out; Info still returns it by ID.
func (r *Registry) ListVisible() []PluginInfo {
	all := r.List()
	out := all[:0]
	for _, p := range all {
		if !p.System {
			out = append(out, p)
		}
	}
	return out
}

func (r *Registry) entryToInfoLocked(e *pluginEntry) PluginInfo {
	m := e.def.Manifest
	perms := make([]PermissionSpec, 0, len(m.Permissions))
	for _, p := range m.Permissions {
		perms = append(perms, PermissionSpec{Name: p, Level: ClassifyPermission(p)})
	}
	reqs := make([]string, 0, len(m.Requires))
	for _, rq := range m.Requires {
		reqs = append(reqs, rq.Service)
	}
	provs := make([]string, 0, len(m.Provides))
	for _, pr := range m.Provides {
		provs = append(provs, pr.Service)
	}
	tier := m.InferTier(e.def.Source == SourceBuiltin)
	var locales []string
	for _, lc := range m.Contributes.Locales {
		// Same canonical tag the resolved locale packs use (e.g. ja_jp → ja-JP).
		if canon, ok := i18n.ParseLocale(lc.Locale); ok {
			locales = append(locales, string(canon))
		}
	}
	return PluginInfo{
		ID:                  m.ID,
		Version:             m.Version,
		Name:                m.Name,
		Description:         m.Description,
		Publisher:           m.Publisher,
		License:             m.License,
		Homepage:            m.Homepage,
		Icon:                ResolvePluginIcon(m.Icon, e.def.InstallDir, e.def.Source == SourceBuiltin),
		Source:              e.def.Source,
		Trust:               e.def.Trust,
		Tier:                tier,
		State:               e.state,
		Enabled:             e.def.Desired,
		Removable:           e.def.Removable,
		System:              e.def.System,
		Error:               e.errMsg,
		DegradedReason:      e.degradedReason,
		Permissions:         perms,
		ApprovedPermissions: append([]string(nil), e.def.ApprovedPermissions...),
		NeedsApproval:       e.def.NeedsApproval,
		Risks:               ManifestRisks(m, tier),
		Locales:             locales,
		Requires:            reqs,
		Provides:            provs,
		Settings:            m.Settings,
		InstallDir:          e.def.InstallDir,
		EntryHash:           e.def.EntryHash,
		EntryPath:           e.def.EntryPath,
		LogPath:             e.def.LogPath,
		UpdatedAt:           e.updatedAt,
	}
}
