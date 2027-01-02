package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/plugin/market"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	rtsvc "github.com/Nwflower/reims-go/internal/service/runtime"
	"github.com/Nwflower/reims-go/internal/version"
)

// PluginUIContributions aggregates all active declarative plugin UI contributions
// for the frontend in a single round-trip (§4.2, §10).
type PluginUIContributions struct {
	SafeMode       bool                               `json:"safe_mode"`
	CrashDetected  bool                               `json:"crash_detected"`
	Menus          []plugin.MenuContribution          `json:"menus,omitempty"`
	VMCards        []plugin.VMCardContribution        `json:"vm_cards,omitempty"`
	SettingsPages  []plugin.SettingsPageContribution  `json:"settings_pages,omitempty"`
	StatusItems    []plugin.StatusItemContribution    `json:"status_items,omitempty"`
	Panels         []plugin.PanelContribution         `json:"panels,omitempty"`
	Views          []plugin.ViewContribution          `json:"views,omitempty"`
	ImageSources   []plugin.ImageSourceContribution   `json:"image_sources,omitempty"`
	VMTemplates    []plugin.VMTemplateContribution    `json:"vm_templates,omitempty"`
	Themes         []plugin.ThemeContribution         `json:"themes,omitempty"`
	Locales        []plugin.ResolvedLocalePack        `json:"locales,omitempty"`
	RuntimeSources []plugin.RuntimeSourceContribution `json:"runtime_sources,omitempty"`
	RuntimeKinds   []rt.KindSpec                      `json:"runtime_kinds,omitempty"`
	Drivers        []driver.DriverSummary             `json:"drivers,omitempty"`
	AssetToken     string                             `json:"asset_token,omitempty"`
}

func (a *App) getPluginMarket() *market.MarketClient {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.dataRootUsableLocked() {
		// Keep the index in memory until the data folder is writable.
		return market.NewMarketClient(market.MarketClientOptions{HostVersion: version.Version})
	}
	if a.shell.pluginMarket != nil {
		return a.shell.pluginMarket
	}
	dataRoot := ""
	if a.cfg != nil {
		dataRoot = a.cfg.DataRoot
	}
	a.shell.pluginMarket = market.NewMarketClient(market.MarketClientOptions{
		Layout:      plugin.NewPluginsLayout(dataRoot),
		HostVersion: version.Version,
	})
	return a.shell.pluginMarket
}

func (a *App) emitPluginLogLine(vmName, source, line string) {
	mgr := a.currentPlugins().pluginMgr
	if mgr != nil {
		mgr.Registry().Hooks().EmitLogLine(vmName, source, line)
	}
}

func (a *App) collectPluginDiagnostics(ctx context.Context, vmName string) []plugin.DiagnosticsEntry {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil
	}
	return mgr.Registry().CollectDiagnostics(ctx, vmName, host.RedactText)
}

func buildHostFacts(rep host.Report, rtCaps []string) map[string]any {
	return hostsvc.BuildHostFacts(rep, rtCaps)
}

// --- Wails-bound Plugin & Driver APIs (§10) ---

func (a *App) ListPlugins() []plugin.PluginInfo {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil
	}
	cfg := a.runtimeConfig()
	reg := mgr.Registry()
	infos := mgr.LocalizePluginInfos(reg.ListVisible())
	active, _ := macOSRuntime(&cfg)
	if active == nil {
		return infos
	}
	caps := active.Manifest.EffectiveCapabilities()
	locale := i18n.EffectiveLocale(cfg.Locale)
	for i := range infos {
		info := &infos[i]
		if info.State != plugin.StateActive && info.State != plugin.StateDegraded {
			continue
		}
		manifest, ok := reg.ManifestOf(info.ID)
		if !ok {
			continue
		}
		manifest.Settings = info.Settings
		if settings := plugin.RuntimeUnavailableSettings(manifest, caps, locale); len(settings) > 0 {
			info.RuntimeWarning = i18n.M(locale, "plugin.runtime_settings_skipped", i18n.Vars{
				"settings": strings.Join(settings, ", "),
			})
		}
	}
	return infos
}

func (a *App) InstallPluginArchive(archivePath string) (*plugin.PluginInfo, error) {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	info, err := mgr.InstallLocalArchive(context.Background(), archivePath, plugin.PackageInstallOptions{})
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return info, err
}

func (a *App) LinkPluginDev(dir string) (*plugin.PluginInfo, error) {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	info, err := mgr.LinkDev(context.Background(), dir)
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return info, err
}

func (a *App) EnablePlugin(id string, approveHighRisk bool) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return mgr.Enable(context.Background(), id, approveHighRisk)
}

func (a *App) DisablePlugin(id string) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	if err := mgr.Disable(context.Background(), id); err != nil {
		return err
	}
	a.revokePluginFiles(id)
	a.cancelPluginTasks(id)
	return nil
}

func (a *App) RemovePlugin(id string, purgeData bool) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	if err := mgr.Remove(context.Background(), id, purgeData); err != nil {
		return err
	}
	a.revokePluginFiles(id)
	a.cancelPluginTasks(id)
	return nil
}

func (a *App) GetPluginSettings(pluginID, vmKey string) map[string]any {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return map[string]any{}
	}
	if pluginID == builtin.IDGuestTools {
		vmKey = builtin.GuestSettingsKey(mgr, vmKey)
	}
	return mgr.GetSettings(pluginID, vmKey, true)
}

func (a *App) SetPluginSettings(pluginID, vmKey string, values map[string]any) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return setDeclaredSettings(a, mgr, pluginID, vmKey, values)
}

func setDeclaredSettings(a *App, mgr *plugin.Manager, pluginID, key string, values map[string]any) error {
	if _, changed := values[builtin.IntegrationSetting]; pluginID != builtin.IDGuestTools || !changed {
		return mgr.SetDeclaredSettings(pluginID, key, values)
	}
	ref, ok := driver.ParseVMRef(driver.NormalizeVMKey(key))
	if !ok || ref.DriverID != driver.BuiltinReimsMacOSDriverID {
		return errors.New("invalid Guest Tools VM")
	}
	state := guestState(a, ref.Name)
	state.choiceMu.Lock()
	defer state.choiceMu.Unlock()
	switch values[builtin.IntegrationSetting] {
	case false, "false":
		state.SetDisabling(true)
		defer state.SetDisabling(false)
	}
	err := builtin.SaveGuestChoice(mgr, ref.Name, values)
	if errors.Is(err, builtin.ErrGuestRevocationPending) {
		a.mu.Lock()
		srv, current := a.guestTools, a.pluginMgr == mgr
		a.mu.Unlock()
		if current && srv != nil {
			srv.UnregisterVM(ref.Key())
		}
	}
	return err
}

func (a *App) GetVMPluginSettings(vmKey string) map[string]map[string]any {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return map[string]map[string]any{}
	}
	out := mgr.GetAllVMSettings(vmKey)
	if _, ok := out[builtin.IDGuestTools]; ok {
		out[builtin.IDGuestTools] = mgr.GetSettings(builtin.IDGuestTools, builtin.GuestSettingsKey(mgr, vmKey), true)
	}
	if strings.TrimSpace(vmKey) == "" {
		return out
	}
	var defaultChecked bool
	var defaultAllow bool
	for pluginID, vals := range out {
		if !pluginDeclaresAIAccess(mgr, pluginID) {
			continue
		}
		if _, explicit := mgr.SavedBoolSettingState(pluginID, vmKey, computerUseAccessSetting); explicit {
			continue
		}
		if !defaultChecked {
			defaultAllow = a.computerUseDefaultVMAccess(vmKey)
			defaultChecked = true
		}
		vals[computerUseAccessSetting] = defaultAllow
	}
	return out
}

func (a *App) GetPluginUIContributions() PluginUIContributions {
	a.mu.Lock()
	mgr := a.pluginMgr
	kr := a.shell.runtimeKinds
	dr := a.driverRouter
	a.mu.Unlock()
	if mgr == nil {
		return PluginUIContributions{}
	}
	reg := mgr.Registry()
	uiLocales, _ := mgr.ResolvedLocalePacks()
	overrides := mgr.LocaleOverrides()
	out := PluginUIContributions{
		SafeMode:      mgr.SafeMode(),
		CrashDetected: mgr.CrashDetected(),
		Menus:         overrides.LocalizeMenus(reg.Menus("")),
		Panels:        overrides.LocalizePanels(reg.Panels("")),
		Views:         overrides.LocalizeViews(reg.Views("")),
		ImageSources:  overrides.LocalizeImageSources(reg.ImageSources()),
		Themes:        overrides.LocalizeThemes(reg.Themes()),
		Locales:       uiLocales,
		AssetToken:    mgr.Assets().Token(),
	}
	if kr != nil {
		out.RuntimeKinds = rtsvc.LocalizeKindSpecs(overrides, kr.List())
	}
	out.Drivers = a.desktopDriverSummaries(dr, overrides)
	return out
}

func (a *App) InvokePluginCommand(pluginID, commandID string, args map[string]any) (any, error) {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	if mgr.Registry().IsActive(pluginID) {
		if out, handled, err := a.fyRunCommand(pluginID, commandID, args); handled {
			return out, err
		}
	}
	return mgr.Registry().InvokeCommand(context.Background(), pluginID, commandID, args)
}

func (a *App) GetActiveTheme() plugin.ActiveThemePayload {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return plugin.ActiveThemePayload{ThemeID: builtin.IDThemeDefault}
	}
	return mgr.ActiveThemePayload()
}

func (a *App) SetActiveTheme(themeID, schemeID string) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	err := mgr.SetActiveTheme(themeID, schemeID)
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return err
}

func (a *App) SaveCustomThemeScheme(scheme plugin.CustomThemeScheme) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	err := mgr.SaveCustomThemeScheme(scheme)
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return err
}

func (a *App) DeleteCustomThemeScheme(schemeID string) error {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	err := mgr.DeleteCustomThemeScheme(schemeID)
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return err
}

// InspectPluginArchive runs the unified static security scanner on a local .zip
// package before installing it so the UI can display hard blockers, capabilities,
// and L3 native execution notices.
func (a *App) InspectPluginArchive(archivePath string) (plugin.ScanReport, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	dataRoot := ""
	if a.cfg != nil {
		dataRoot = a.cfg.DataRoot
	}
	a.mu.Unlock()
	tmpDir := plugin.NewPluginsLayout(dataRoot).TmpDir()
	if mgr != nil {
		tmpDir = mgr.Layout().TmpDir()
	}
	return plugin.ScanArchive(archivePath, tmpDir, version.Version, plugin.ScanOptions{
		Keyring: plugin.DefaultKeyring(),
	})
}

// ScanInstalledPlugin runs the unified static risk report against an installed
// or dev-linked plugin directory.
func (a *App) ScanInstalledPlugin(pluginID string) (plugin.ScanReport, error) {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return plugin.ScanReport{}, errors.New("plugin manager not initialized")
	}
	info, ok := mgr.Registry().Info(pluginID)
	if !ok {
		return plugin.ScanReport{}, fmt.Errorf("plugin %q not found", pluginID)
	}
	if info.InstallDir == "" {
		return plugin.ScanReport{
			PluginID:  info.ID,
			Version:   info.Version,
			Name:      info.Name,
			Tier:      info.Tier,
			Trust:     info.Trust,
			Publisher: info.Publisher,
			License:   info.License,
			Passed:    true,
			Headline: plugin.LocalizedText{
				ZhCN: "内置插件状态正常",
				EnUS: "Built-in plugin is healthy",
			},
		}, nil
	}
	rep := plugin.ScanDirectory(info.InstallDir, version.Version, plugin.ScanOptions{
		Keyring: plugin.DefaultKeyring(),
	})
	if info.Trust == plugin.TrustDev {
		rep.Trust = plugin.TrustDev
	}
	return rep, nil
}

// BrowsePluginMarket lazily queries the remote/cached/fallback plugin market
// index (never called at app startup, §8.1, §9).
func (a *App) BrowsePluginMarket(query, kind string, includeAlpha, forceRefresh bool) market.MarketBrowseResult {
	mgr := a.currentPlugins().pluginMgr
	var installed []plugin.PluginInfo
	if mgr != nil {
		installed = mgr.Registry().List()
	}
	return a.getPluginMarket().Browse(context.Background(), installed, market.MarketBrowseOptions{
		Query:        query,
		Kind:         kind,
		IncludeAlpha: includeAlpha,
		ForceRefresh: forceRefresh,
	})
}

// PeekPluginMarket returns the market from memory, disk cache or the embedded
// fallback with no network I/O, so the page can paint before
// BrowsePluginMarket revalidates.
func (a *App) PeekPluginMarket(query, kind string) market.MarketBrowseResult {
	mgr := a.currentPlugins().pluginMgr
	var installed []plugin.PluginInfo
	if mgr != nil {
		installed = mgr.Registry().List()
	}
	return a.getPluginMarket().Peek(installed, market.MarketBrowseOptions{Query: query, Kind: kind, IncludeAlpha: true})
}

// SuggestLanguagePack looks up the market once for a language pack matching
// the OS language, for the first-run screen to offer. It is the one market
// request made without the user opening the market (§8.1), and returns nil
// when a built-in language already covers the OS language, the market is
// unreachable or turned off, or nothing matches.
func (a *App) SuggestLanguagePack() *market.MarketCatalogItem {
	tag := i18n.DetectOSLocaleTag()
	if builtinCoversLocale(string(tag)) {
		return nil
	}
	mgr := a.currentPlugins().pluginMgr
	var installed []plugin.PluginInfo
	if mgr != nil {
		installed = mgr.Registry().List()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return a.getPluginMarket().SuggestLocalePack(ctx, installed, string(tag))
}

// builtinCoversLocale reports whether the built-in zh-CN or en-US catalogs
// already serve tag well enough that a language pack adds nothing.
func builtinCoversLocale(tag string) bool {
	s := strings.ToLower(strings.TrimSpace(tag))
	if s == "" || s == "en" || strings.HasPrefix(s, "en-") {
		return true
	}
	switch s {
	case "zh", "zh-cn", "zh-sg", "zh-hans", "zh-hans-cn", "zh-hans-sg":
		return true
	}
	return false
}

// MarketInstallProgress is emitted as "reims:plugin-install" while
// InstallMarketPlugin runs. Total is 0 when the size is unknown.
type MarketInstallProgress struct {
	ID    string `json:"id"`
	Phase string `json:"phase"` // "download" | "install"
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

// InstallMarketPlugin downloads, verifies SHA-256, static-scans, and installs
// a plugin from the market index.
func (a *App) InstallMarketPlugin(pluginID string, includeAlpha bool) (*plugin.PluginInfo, error) {
	return a.installMarketPlugin(pluginID, "", includeAlpha)
}

// InstallMarketPluginVersion downloads, verifies SHA-256, static-scans, and
// installs a specific version of a plugin from the market index.
func (a *App) InstallMarketPluginVersion(pluginID, ver string) (*plugin.PluginInfo, error) {
	return a.installMarketPlugin(pluginID, ver, true)
}

func (a *App) installMarketPlugin(pluginID, ver string, includeAlpha bool) (*plugin.PluginInfo, error) {
	mgr := a.currentPlugins().pluginMgr
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	var (
		progMu   sync.Mutex
		phase    = market.MarketPhaseDownload
		lastEmit time.Time
	)
	emit := func(p MarketInstallProgress) {
		a.emit("reims:plugin-install", p)
	}
	info, err := a.getPluginMarket().InstallFromMarket(context.Background(), mgr, pluginID, market.MarketInstallOptions{
		Version:      ver,
		IncludeAlpha: includeAlpha,
		OnPhase: func(ph string) {
			progMu.Lock()
			phase = ph
			progMu.Unlock()
			emit(MarketInstallProgress{ID: pluginID, Phase: ph})
		},
		OnProgress: func(done, total int64) {
			progMu.Lock()
			// ~12 updates a second is smooth enough; always send the last one.
			now := time.Now()
			if now.Sub(lastEmit) < 80*time.Millisecond && (total <= 0 || done < total) {
				progMu.Unlock()
				return
			}
			lastEmit = now
			ph := phase
			progMu.Unlock()
			emit(MarketInstallProgress{ID: pluginID, Phase: ph, Done: done, Total: total})
		},
	})
	if err == nil {
		a.emitStateChangedScope("plugins")
	}
	return info, err
}
