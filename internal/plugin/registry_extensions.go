package plugin

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// --- Extension point registration (all reversible via Scope.OnDispose) ---

// addScoped appends item to list until sc is disposed. admit, when set, decides
// under the lock whether the list still takes it; same finds the item again.
func addScoped[T any](r *Registry, sc *Scope, list *[]T, item T, same func(T) bool, admit func() bool) {
	r.mu.Lock()
	ok := admit == nil || admit()
	if ok {
		*list = append(*list, item)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	sc.OnDispose(func() {
		r.mu.Lock()
		*list = slices.DeleteFunc(*list, same)
		r.mu.Unlock()
	})
}

// listScoped copies a list for a reader; the copy is never nil.
func listScoped[T any](r *Registry, list *[]T) []T {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]T{}, *list...)
}

func countFunc[T any](list []T, match func(T) bool) int {
	n := 0
	for _, item := range list {
		if match(item) {
			n++
		}
	}
	return n
}

func (r *Registry) RegisterTheme(sc *Scope, th ThemeContribution) {
	if th.ID == "" {
		return
	}
	th.PluginID = sc.PluginID()
	r.mu.Lock()
	r.themes[th.ID] = th
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		if cur, ok := r.themes[th.ID]; ok && cur.PluginID == sc.PluginID() {
			delete(r.themes, th.ID)
			if r.activeThemeID == th.ID {
				r.activeThemeID = ""
			}
		}
		r.mu.Unlock()
	})
}

func (r *Registry) SetActiveTheme(themeID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if themeID == "" || themeID == "builtin.theme.default" {
		r.activeThemeID = ""
		return nil
	}
	if _, ok := r.themes[themeID]; !ok {
		return fmt.Errorf("theme %q not registered", themeID)
	}
	r.activeThemeID = themeID
	return nil
}

func (r *Registry) ActiveTheme() *ThemeContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.activeThemeID == "" {
		return nil
	}
	th, ok := r.themes[r.activeThemeID]
	if !ok {
		return nil
	}
	cp := th
	return &cp
}

func (r *Registry) Themes() []ThemeContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ThemeContribution, 0, len(r.themes))
	for _, th := range r.themes {
		out = append(out, th)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// PluginOwnsTheme reports whether pluginID declares or currently registers
// themeID. Works even when external plugins are not activated (e.g. safe mode).
func (r *Registry) PluginOwnsTheme(pluginID, themeID string) bool {
	if pluginID == "" || themeID == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if th, ok := r.themes[themeID]; ok && th.PluginID == pluginID {
		return true
	}
	if e, ok := r.entries[pluginID]; ok {
		for _, th := range e.def.Manifest.Contributes.Themes {
			if th.ID == themeID {
				return true
			}
		}
	}
	return false
}

// ThemeOwner returns the plugin ID that registers or declares themeID, or "".
func (r *Registry) ThemeOwner(themeID string) string {
	if themeID == "" {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if th, ok := r.themes[themeID]; ok && th.PluginID != "" {
		return th.PluginID
	}
	for pid, e := range r.entries {
		for _, th := range e.def.Manifest.Contributes.Themes {
			if th.ID == themeID {
				return pid
			}
		}
	}
	return ""
}

func (r *Registry) RegisterUIScript(sc *Scope, us UIScriptContribution) {
	if us.ID == "" {
		return
	}
	us.PluginID = sc.PluginID()
	r.mu.Lock()
	r.uiScripts[us.ID] = us
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		if cur, ok := r.uiScripts[us.ID]; ok && cur.PluginID == sc.PluginID() {
			delete(r.uiScripts, us.ID)
		}
		r.mu.Unlock()
	})
}

func (r *Registry) UIScripts() []UIScriptContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]UIScriptContribution, 0, len(r.uiScripts))
	for _, s := range r.uiScripts {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *Registry) RegisterLocale(sc *Scope, lc LocaleContribution) {
	canon, ok := i18n.ParseLocale(lc.Locale)
	if !ok {
		return
	}
	lc.Locale = string(canon)
	if lc.Fallback != "" {
		if fb, ok := i18n.ParseLocale(lc.Fallback); ok {
			lc.Fallback = string(fb)
		} else {
			lc.Fallback = ""
		}
	}
	lc.PluginID = sc.PluginID()
	r.mu.Lock()
	if ent := r.entries[lc.PluginID]; ent != nil {
		lc.TrustRank = localeTrustRank(ent.def.Source, ent.def.Trust)
	}
	r.locales[lc.Locale] = append(r.locales[lc.Locale], lc)
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		list := r.locales[lc.Locale]
		kept := list[:0]
		for _, item := range list {
			if item.PluginID != sc.PluginID() {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(r.locales, lc.Locale)
		} else {
			r.locales[lc.Locale] = kept
		}
		r.mu.Unlock()
	})
}

// Locales returns a deterministic snapshot of all active locale contributions.
func (r *Registry) Locales() []LocaleContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []LocaleContribution
	for _, list := range r.locales {
		out = append(out, list...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Locale != out[j].Locale {
			return out[i].Locale < out[j].Locale
		}
		if out[i].TrustRank != out[j].TrustRank {
			return out[i].TrustRank < out[j].TrustRank
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].PluginID < out[j].PluginID
	})
	return out
}

// ManifestOf returns the parsed Manifest of a registered plugin if present.
func (r *Registry) ManifestOf(id string) (Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ent, ok := r.entries[id]
	if !ok || ent == nil {
		return Manifest{}, false
	}
	return ent.def.Manifest, true
}

func (r *Registry) RegisterInputFilter(sc *Scope, flt InputFilterContribution) {
	if flt.Event == "" || flt.Transform == "" {
		return
	}
	flt.PluginID = sc.PluginID()
	addScoped(r, sc, &r.inputFilters, flt, func(x InputFilterContribution) bool { return x.PluginID == flt.PluginID && x.ID == flt.ID }, nil)
}

func (r *Registry) InputFilters() []InputFilterContribution { return listScoped(r, &r.inputFilters) }

func (r *Registry) RegisterVMTemplate(sc *Scope, tpl VMTemplateContribution) {
	if tpl.ID == "" {
		return
	}
	tpl.PluginID = sc.PluginID()
	addScoped(r, sc, &r.vmTemplates, tpl, func(x VMTemplateContribution) bool { return x.PluginID == tpl.PluginID && x.ID == tpl.ID }, nil)
}

func (r *Registry) VMTemplates() []VMTemplateContribution { return listScoped(r, &r.vmTemplates) }

func (r *Registry) RegisterRuntimeSource(sc *Scope, rs RuntimeSourceContribution) {
	if rs.ID == "" || rs.IndexURL == "" {
		return
	}
	rs.PluginID = sc.PluginID()
	addScoped(r, sc, &r.runtimeSources, rs, func(x RuntimeSourceContribution) bool { return x.PluginID == rs.PluginID && x.ID == rs.ID }, nil)
}

func (r *Registry) RuntimeSources() []RuntimeSourceContribution {
	return listScoped(r, &r.runtimeSources)
}

var rePluginRuntimeEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func isSafeRuntimeKindExecutable(name string) bool {
	if name == "" || name == "." || name == ".." || strings.TrimSpace(name) != name {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name && !filepath.IsAbs(name) && filepath.VolumeName(name) == ""
}

func isSafeRuntimeKindRelPath(rel string) bool {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return true
	}
	if strings.ContainsAny(rel, `:`+"\x00") {
		return false
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	if strings.HasPrefix(norm, "/") {
		return false
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return false
		}
	}
	return filepath.IsLocal(filepath.FromSlash(norm))
}

func validRuntimeKindContribution(rk RuntimeKindContribution) bool {
	if rk.ControlExecutable != "" && !isSafeRuntimeKindExecutable(rk.ControlExecutable) {
		return false
	}
	if rk.UtilityExecutable != "" && !isSafeRuntimeKindExecutable(rk.UtilityExecutable) {
		return false
	}
	if rk.ControlQemuEnv != "" && !rePluginRuntimeEnvName.MatchString(rk.ControlQemuEnv) {
		return false
	}
	for _, rel := range rk.RequiredFiles {
		if !isSafeRuntimeKindRelPath(rel) {
			return false
		}
	}
	return true
}

func (r *Registry) RegisterRuntimeKind(sc *Scope, rk RuntimeKindContribution) {
	rk.Kind = strings.TrimSpace(rk.Kind)
	rk.ControlExecutable = strings.TrimSpace(rk.ControlExecutable)
	rk.UtilityExecutable = strings.TrimSpace(rk.UtilityExecutable)
	rk.ControlQemuEnv = strings.TrimSpace(rk.ControlQemuEnv)
	if rk.Kind == "" || !validRuntimeKindContribution(rk) {
		return
	}
	pid := sc.PluginID()
	rk.PluginID = pid
	r.mu.Lock()
	if r.runtimeKindOwners == nil {
		r.runtimeKindOwners = make(map[string][]RuntimeKindContribution)
	}
	list := r.runtimeKindOwners[rk.Kind]
	replaced := false
	for i := range list {
		if list[i].PluginID == pid {
			list[i] = rk
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, rk)
	}
	r.runtimeKindOwners[rk.Kind] = list
	r.runtimeKinds[rk.Kind] = list[0]
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		owners := r.runtimeKindOwners[rk.Kind]
		next := owners[:0]
		for _, item := range owners {
			if item.PluginID != pid {
				next = append(next, item)
			}
		}
		if len(next) == 0 {
			delete(r.runtimeKindOwners, rk.Kind)
			delete(r.runtimeKinds, rk.Kind)
		} else {
			r.runtimeKindOwners[rk.Kind] = next
			r.runtimeKinds[rk.Kind] = next[0]
		}
		r.mu.Unlock()
	})
}

func (r *Registry) RuntimeKinds() []RuntimeKindContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RuntimeKindContribution, 0, len(r.runtimeKinds))
	for _, rk := range r.runtimeKinds {
		out = append(out, rk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

func (r *Registry) RegisterGuestDriver(sc *Scope, driverID string, drv any) {
	if driverID == "" || drv == nil {
		return
	}
	owner := ""
	if sc != nil {
		owner = sc.PluginID()
	}
	r.mu.Lock()
	r.guestDrivers[driverID] = drv
	if r.guestDriverOwners == nil {
		r.guestDriverOwners = make(map[string]string)
	}
	r.guestDriverOwners[driverID] = owner
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		if r.guestDriverOwners[driverID] == owner {
			delete(r.guestDrivers, driverID)
			delete(r.guestDriverOwners, driverID)
		}
		r.mu.Unlock()
	})
}

func (r *Registry) GuestDriver(driverID string) (any, bool) {
	r.mu.RLock()
	drv, ok := r.guestDrivers[driverID]
	r.mu.RUnlock()
	return drv, ok
}

// GuestDriverOwner returns the plugin ID that currently owns the registered
// guest driver for driverID.
func (r *Registry) GuestDriverOwner(driverID string) (string, bool) {
	r.mu.RLock()
	owner, ok := r.guestDriverOwners[driverID]
	r.mu.RUnlock()
	return owner, ok
}

// GuestDriverTrust returns the trust level of the plugin that registered driverID.
func (r *Registry) GuestDriverTrust(driverID string) (TrustLevel, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	owner, ok := r.guestDriverOwners[driverID]
	if !ok || owner == "" {
		return "", false
	}
	entry, ok := r.entries[owner]
	if !ok || entry == nil {
		return "", false
	}
	return entry.def.Trust, true
}

func (r *Registry) GuestDrivers() map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]any, len(r.guestDrivers))
	for k, v := range r.guestDrivers {
		out[k] = v
	}
	return out
}

// RegisterDownloader registers a pluggable file/region downloader scoped to sc.
func (r *Registry) RegisterDownloader(sc *Scope, contrib DownloaderContribution, provider downloader.Provider) {
	if contrib.ID == "" || provider == nil {
		return
	}
	contrib.PluginID = sc.PluginID()
	key := sc.PluginID() + ":" + contrib.ID
	r.mu.Lock()
	r.downloaders[key] = RegisteredDownloader{Contribution: contrib, Provider: provider}
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		delete(r.downloaders, key)
		r.mu.Unlock()
	})
}

// Downloaders returns all currently active downloader contributions ordered by
// descending priority.
func (r *Registry) Downloaders() []DownloaderContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DownloaderContribution, 0, len(r.downloaders))
	for _, d := range r.downloaders {
		out = append(out, d.Contribution)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ActiveDownloader returns the highest-priority active downloader provider.
func (r *Registry) ActiveDownloader() (DownloaderContribution, downloader.Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var (
		best  RegisteredDownloader
		found bool
	)
	for _, d := range r.downloaders {
		if !found ||
			d.Contribution.Priority > best.Contribution.Priority ||
			(d.Contribution.Priority == best.Contribution.Priority && d.Contribution.ID < best.Contribution.ID) {
			best = d
			found = true
		}
	}
	if !found {
		return DownloaderContribution{}, nil, false
	}
	return best.Contribution, best.Provider, true
}

// DeclaredDriverIDs returns all guest driver IDs declared in pluginID's manifest
// without invoking inUseChecker (safe to call from SetInUseChecker).
func (r *Registry) DeclaredDriverIDs(pluginID string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e := r.entries[pluginID]
	if e == nil {
		return nil
	}
	var out []string
	for _, gd := range e.def.Manifest.Contributes.GuestDrivers {
		if gd.ID != "" {
			out = append(out, gd.ID)
		}
	}
	return out
}

// DeclaredVMRoots returns VM root declarations from every registered plugin,
// including disabled ones, so their VMs remain visible as driver_unavailable.
func (r *Registry) DeclaredVMRoots() map[string][]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := map[string][]string{}
	seen := map[string]bool{}
	for _, e := range r.entries {
		for _, gd := range e.def.Manifest.Contributes.GuestDrivers {
			for _, root := range gd.VMRoots {
				root = strings.TrimSpace(root)
				key := gd.ID + "\x00" + root
				if gd.ID == "" || root == "" || seen[key] {
					continue
				}
				seen[key] = true
				out[gd.ID] = append(out[gd.ID], root)
			}
		}
	}
	return out
}

func (r *Registry) RegisterCommand(sc *Scope, contrib CommandContribution, handler CommandHandler) {
	if contrib.ID == "" || handler == nil {
		return
	}
	contrib.PluginID = sc.PluginID()
	key := sc.PluginID() + ":" + contrib.ID
	r.mu.Lock()
	r.commands[key] = RegisteredCommand{Contribution: contrib, Handler: handler}
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		delete(r.commands, key)
		r.mu.Unlock()
	})
}

func (r *Registry) Commands() []CommandContribution {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]CommandContribution, 0, len(r.commands))
	for _, c := range r.commands {
		out = append(out, c.Contribution)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// InvokeCommand executes a registered plugin command with the §4.3 30s timeout.
func (r *Registry) InvokeCommand(ctx context.Context, pluginID, commandID string, args map[string]any) (any, error) {
	r.mu.RLock()
	cmd, ok := r.commands[pluginID+":"+commandID]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("command %q not found on plugin %q", commandID, pluginID)
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return cmd.Handler(callCtx, args)
}

// RegisterInProcessEndpoint binds an in-process RPC endpoint to sc. Disposing
// sc removes the endpoint so disabled built-in plugins leave zero residue.
func (r *Registry) RegisterInProcessEndpoint(sc *Scope, ep InProcessEndpoint) {
	if sc == nil || ep == nil {
		return
	}
	pid := sc.PluginID()
	r.mu.Lock()
	r.inProcessEndpoints[pid] = ep
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		if r.inProcessEndpoints[pid] == ep {
			delete(r.inProcessEndpoints, pid)
		}
		r.mu.Unlock()
	})
}

// InProcessEndpoint returns the active in-process endpoint for pluginID, if any.
func (r *Registry) InProcessEndpoint(pluginID string) InProcessEndpoint {
	r.mu.RLock()
	ep := r.inProcessEndpoints[pluginID]
	r.mu.RUnlock()
	return ep
}

// InProcessEndpoints returns a snapshot of all active in-process endpoints.
func (r *Registry) InProcessEndpoints() []InProcessEndpoint {
	r.mu.RLock()
	out := make([]InProcessEndpoint, 0, len(r.inProcessEndpoints))
	for _, ep := range r.inProcessEndpoints {
		if ep != nil {
			out = append(out, ep)
		}
	}
	r.mu.RUnlock()
	return out
}
