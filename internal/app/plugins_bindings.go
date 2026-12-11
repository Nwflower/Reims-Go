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
	if a.needsSetup {
		// The first-run screen has not chosen a data folder yet (a.cfg holds
		// only the default suggestion), so nothing may be cached or
		// downloaded into it. A throwaway client keeps the index in memory;
		// the first call after setup builds the real one.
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr != nil {
		mgr.Registry().Hooks().EmitLogLine(vmName, source, line)
	}
}

func (a *App) collectPluginDiagnostics(ctx context.Context, vmName string) []plugin.DiagnosticsEntry {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil
	}
	return mgr.Registry().CollectDiagnostics(ctx, vmName, host.RedactText)
}

func buildHostFacts(rep host.Report, rtCaps []string) map[string]any {
	gpuKind := "unknown"
	if rep.RecommendedGPU != nil {
		gpuKind = string(rep.RecommendedGPU.Kind)
	}
	facts := map[string]any{
		"host.os":                rep.OS,
		"host.arch":              rep.Arch,
		"host.whpx":              string(rep.WHPX),
		"host.whpx_irqchip":      rep.WHPXCaps.KernelIrqchipAvailable,
		"host.whpx_nested_virt":  rep.WHPXCaps.NestedVirtProperty,
		"host.needs_cold_reboot": rep.NeedsColdRebootWorkaround,
		"host.gpu_kind":          gpuKind,
		"runtime.capabilities":   rtCaps,
	}
	if rep.MemorySpec != nil && rep.MemorySpec.SpeedMHz > 0 {
		facts["host.memory_speed_mhz"] = rep.MemorySpec.SpeedMHz
		if rep.MemorySpec.MemoryType > 0 {
			facts["host.memory_type"] = rep.MemorySpec.MemoryType
		}
	}
	return facts
}

// --- Wails-bound Plugin & Driver APIs (§10) ---

func (a *App) ListPlugins() []plugin.PluginInfo {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil
	}
	cfg := a.runtimeConfig()
	reg := mgr.Registry()
	infos := mgr.LocalizePluginInfos(reg.ListVisible())
	active, _ := rt.ResolveActive(&cfg)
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	info, err := mgr.InstallLocalArchive(context.Background(), archivePath, plugin.PackageInstallOptions{})
	if err == nil {
		a.emitStateChanged()
	}
	return info, err
}

func (a *App) LinkPluginDev(dir string) (*plugin.PluginInfo, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	info, err := mgr.LinkDev(context.Background(), dir)
	if err == nil {
		a.emitStateChanged()
	}
	return info, err
}

func (a *App) EnablePlugin(id string, approveHighRisk bool) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return mgr.Enable(context.Background(), id, approveHighRisk)
}

func (a *App) DisablePlugin(id string) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return map[string]any{}
	}
	return mgr.GetSettings(pluginID, vmKey, true)
}

func (a *App) SetPluginSettings(pluginID, vmKey string, values map[string]any) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return mgr.SetSettings(pluginID, vmKey, values)
}

func (a *App) GetVMPluginSettings(vmKey string) map[string]map[string]any {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return map[string]map[string]any{}
	}
	return mgr.GetAllVMSettings(vmKey)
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
	out := PluginUIContributions{
		SafeMode:       mgr.SafeMode(),
		CrashDetected:  mgr.CrashDetected(),
		Menus:          mgr.LocalizeMenus(reg.Menus("")),
		VMCards:        mgr.LocalizeVMCards(reg.VMCards()),
		SettingsPages:  mgr.LocalizeSettingsPages(reg.SettingsPages()),
		StatusItems:    mgr.LocalizeStatusItems(reg.StatusItems()),
		Panels:         mgr.LocalizePanels(reg.Panels("")),
		Views:          mgr.LocalizeViews(reg.Views("")),
		ImageSources:   mgr.LocalizeImageSources(reg.ImageSources()),
		VMTemplates:    reg.VMTemplates(),
		Themes:         reg.Themes(),
		Locales:        uiLocales,
		RuntimeSources: reg.RuntimeSources(),
		AssetToken:     mgr.Assets().Token(),
	}
	if kr != nil {
		out.RuntimeKinds = kr.List()
	}
	out.Drivers = desktopDriverSummaries(dr)
	return out
}

func (a *App) InvokePluginCommand(pluginID, commandID string, args map[string]any) (any, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	return mgr.Registry().InvokeCommand(context.Background(), pluginID, commandID, args)
}

func (a *App) GetActiveTheme() plugin.ActiveThemePayload {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return plugin.ActiveThemePayload{ThemeID: builtin.IDThemeDefault}
	}
	return mgr.ActiveThemePayload()
}

func (a *App) SetActiveTheme(themeID, schemeID string) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	err := mgr.SetActiveTheme(themeID, schemeID)
	if err == nil {
		a.emitStateChanged()
	}
	return err
}

func (a *App) SaveCustomThemeScheme(scheme plugin.CustomThemeScheme) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return mgr.SaveCustomThemeScheme(scheme)
}

func (a *App) DeleteCustomThemeScheme(schemeID string) error {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return errors.New("plugin manager not initialized")
	}
	return mgr.DeleteCustomThemeScheme(schemeID)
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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
		a.emitStateChanged()
	}
	return info, err
}
