package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestLocalizedTextExtraLocales(t *testing.T) {
	var lt LocalizedText
	raw := `{"zh-CN":"日语包","en-US":"Japanese Pack","ja-jp":"日本語パック"}`
	if err := json.Unmarshal([]byte(raw), &lt); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !lt.HasAny() {
		t.Fatal("expected HasAny=true")
	}
	if got := lt.Get("ja-JP"); got != "日本語パック" {
		t.Fatalf("Get(ja-JP) = %q, want 日本語パック", got)
	}
	if got := lt.Get("zh-CN"); got != "日语包" {
		t.Fatalf("Get(zh-CN) = %q", got)
	}
	if got := lt.Get("fr-FR"); got != "Japanese Pack" {
		t.Fatalf("Get(fr-FR) fallback = %q, want Japanese Pack", got)
	}
}

func TestValidateLocaleContribution(t *testing.T) {
	dir := t.TempDir()
	locDir := filepath.Join(dir, "locales")
	if err := os.MkdirAll(locDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locDir, "ja-JP.json"), []byte(`{"sidebarSettings":"設定"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	okContrib := LocaleContribution{Locale: "ja-JP", Label: "日本語", File: "locales/ja-JP.json"}
	if err := ValidateLocaleContribution(okContrib, dir); err != nil {
		t.Fatalf("expected valid locale contribution, got: %v", err)
	}

	if err := ValidateLocaleContribution(LocaleContribution{Locale: "ja-JP"}, dir); err == nil {
		t.Fatal("expected error for empty locale contribution")
	}
	if err := ValidateLocaleContribution(LocaleContribution{Locale: "bad/tag", Messages: map[string]string{"a": "b"}}, dir); err == nil {
		t.Fatal("expected error for invalid locale tag")
	}
	if err := ValidateLocaleContribution(LocaleContribution{Locale: "ja-JP", File: "../secret.json"}, dir); err == nil {
		t.Fatal("expected error for path traversal")
	}
	if err := ValidateLocaleContribution(LocaleContribution{Locale: "ja-JP", File: "locales/ja-JP.txt"}, dir); err == nil {
		t.Fatal("expected error for non-.json locale file")
	}
}

func TestManagerResolvedLocalePacks(t *testing.T) {
	dataRoot := t.TempDir()
	devDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(devDir, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "locales", "ja-JP.json"), []byte(`{"sidebarSettings":"設定","language":"言語"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "locales", "ja-JP.backend.json"), []byte(`{"doctor.os":"OS (JP)"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"schema": 1,
		"id": "community.locale.ja",
		"version": "1.0.0",
		"name": {"zh-CN": "日语语言包", "en-US": "Japanese Pack", "ja-JP": "日本語パック"},
		"description": {"zh-CN": "日语翻译", "en-US": "Japanese translations"},
		"contributes": {
			"locales": [
				{
					"locale": "ja_jp",
					"label": "日本語",
					"fallback": "en-US",
					"file": "locales/ja-JP.json",
					"backendFile": "locales/ja-JP.backend.json",
					"messages": {"themeDark": "ダーク"}
				}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.2.6"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.LinkDev(context.Background(), devDir); err != nil {
		t.Fatalf("LinkDev: %v", err)
	}
	if err := mgr.Enable(context.Background(), "community.locale.ja", false); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	// The GUI switches to this tag after enabling, so it must match the pack's canonical tag.
	if info, ok := mgr.Registry().Info("community.locale.ja"); !ok || len(info.Locales) != 1 || info.Locales[0] != "ja-JP" {
		t.Fatalf("PluginInfo.Locales = %v, want [ja-JP]", info.Locales)
	}

	uiPacks, backendPacks := mgr.ResolvedLocalePacks()
	if len(uiPacks) != 1 {
		t.Fatalf("expected 1 UI locale pack, got %d", len(uiPacks))
	}
	p := uiPacks[0]
	if p.Locale != "ja-JP" || p.Label != "日本語" || p.Fallback != "en-US" {
		t.Fatalf("unexpected pack metadata: %+v", p)
	}
	if p.Messages["sidebarSettings"] != "設定" || p.Messages["themeDark"] != "ダーク" {
		t.Fatalf("unexpected merged UI messages: %+v", p.Messages)
	}
	bp, ok := backendPacks[i18n.Locale("ja-JP")]
	if !ok || bp.Messages["doctor.os"] != "OS (JP)" {
		t.Fatalf("unexpected backend catalog: %+v", backendPacks)
	}

	// Disabling the plugin removes the locale pack cleanly.
	if err := mgr.Disable(context.Background(), "community.locale.ja"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	uiPacks, backendPacks = mgr.ResolvedLocalePacks()
	if len(uiPacks) != 0 || len(backendPacks) != 0 {
		t.Fatalf("expected empty locale packs after disable, got ui=%d backend=%d", len(uiPacks), len(backendPacks))
	}
}

func TestDualTrackLocaleV2FontsAndPluginOverrides(t *testing.T) {
	dataRoot := t.TempDir()

	// 1. Create functional plugin `acme.snap` with private l10n (`locales/en-US.json`, `locales/zh-CN.json`).
	funcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(funcDir, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(funcDir, "locales", "en-US.json"), []byte(`{
		"status.ok": {"message": "Backed up {count} items", "$comment": "Backup summary"}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(funcDir, "locales", "zh-CN.json"), []byte(`{
		"status.ok": "已备份 {count} 项"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	funcManifest := `{
		"schema": 1,
		"id": "acme.snap",
		"version": "1.0.0",
		"name": {"zh-CN": "快照助手", "en-US": "Snap Helper"},
		"description": {"zh-CN": "自动快照", "en-US": "Auto snapshots"},
		"l10n": "locales",
		"permissions": ["ui:slot"],
		"settings": {
			"x-scope": "app",
			"properties": {
				"keep_count": {
					"type": "integer",
					"title": {"zh-CN": "保留份数", "en-US": "Keep count"},
					"default": 5
				}
			}
		},
		"contributes": {
			"menus": [
				{"id": "quick", "slot": "vm.toolbar", "command": "snap.now", "title": {"zh-CN": "立即备份", "en-US": "Backup Now"}}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(funcDir, "plugin.json"), []byte(funcManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Create standalone Language Pack `official.lang.ja-jp` with domain files, legacy font metadata, and pluginOverrides for `acme.snap`.
	langDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(langDir, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(langDir, "locales", "core.json"), []byte(`{"sidebarSettings": "設定"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(langDir, "locales", "native.json"), []byte(`{"tray.quit": "Reims-Go を終了"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	langManifest := `{
		"schema": 1,
		"id": "official.lang.ja-jp",
		"version": "1.0.0",
		"name": {"zh-CN": "日语语言包", "en-US": "Japanese Language Pack", "ja-JP": "日本語言語パック"},
		"description": {"en-US": "Japanese UI and CLI localization"},
		"contributes": {
			"locales": [
				{
					"locale": "ja-JP",
					"label": "日本語",
					"fallback": "en-US",
					"files": {
						"core": "locales/core.json",
						"native": "locales/native.json"
					},
					"fonts": [
						{"family": "Reims Noto JP", "file": "fonts/noto-jp-ui.woff2", "weight": "400"}
					],
					"pluginOverrides": {
						"acme.snap": {
							"manifest": {
								"name": "スナップヘルパー",
								"description": "自動スナップショット",
								"fields": {
									"setting.keep_count.title": "保持数",
									"menu.quick.title": "今すぐバックアップ"
								}
							},
							"messages": {
								"status.ok": "{count} 件をバックアップしました"
							}
						}
					}
				}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(langDir, "plugin.json"), []byte(langManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.2.8"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.LinkDev(context.Background(), funcDir); err != nil {
		t.Fatalf("LinkDev funcDir: %v", err)
	}
	if err := mgr.Enable(context.Background(), "acme.snap", false); err != nil {
		t.Fatalf("Enable acme.snap: %v", err)
	}
	if _, err := mgr.LinkDev(context.Background(), langDir); err != nil {
		t.Fatalf("LinkDev langDir: %v", err)
	}
	if err := mgr.Enable(context.Background(), "official.lang.ja-jp", false); err != nil {
		t.Fatalf("Enable official.lang.ja-jp: %v", err)
	}

	uiPacks, backendPacks := mgr.ResolvedLocalePacks()
	var jaPack *ResolvedLocalePack
	for i := range uiPacks {
		if uiPacks[i].Locale == "ja-JP" {
			jaPack = &uiPacks[i]
			break
		}
	}
	if jaPack == nil {
		t.Fatalf("ja-JP pack missing in %+v", uiPacks)
	}
	if jaPack.Messages["sidebarSettings"] != "設定" {
		t.Fatalf("jaPack.Messages[sidebarSettings] = %q, want 設定", jaPack.Messages["sidebarSettings"])
	}
	if jaPack.PluginMessages["acme.snap"]["status.ok"] != "{count} 件をバックアップしました" {
		t.Fatalf("unexpected PluginMessages: %+v", jaPack.PluginMessages)
	}
	if backendPacks[i18n.Locale("ja-JP")].Messages["tray.quit"] != "Reims-Go を終了" {
		t.Fatalf("unexpected backend pack: %+v", backendPacks)
	}

	// Verify PluginL10nBundle merges acme.snap's own en-US fallback + ja-JP override.
	bundle := mgr.PluginL10nBundle("acme.snap", i18n.Locale("ja-JP"))
	if bundle["status.ok"] != "{count} 件をバックアップしました" {
		t.Fatalf("PluginL10nBundle(ja-JP) = %+v", bundle)
	}

	// Verify LocalizePluginInfos and LocalizeMenus apply manifest overrides non-destructively.
	infos := mgr.LocalizePluginInfos(mgr.Registry().List())
	var snapInfo *PluginInfo
	for i := range infos {
		if infos[i].ID == "acme.snap" {
			snapInfo = &infos[i]
			break
		}
	}
	if snapInfo == nil || snapInfo.Name.Get("ja-JP") != "スナップヘルパー" {
		t.Fatalf("LocalizePluginInfos failed: %+v", snapInfo)
	}
	if snapInfo.Settings.Properties["keep_count"].Title.Get("ja-JP") != "保持数" {
		t.Fatalf("Settings property title override failed: %+v", snapInfo.Settings.Properties["keep_count"])
	}
	menus := mgr.LocaleOverrides().LocalizeMenus(mgr.Registry().Menus(""))
	if len(menus) != 1 || menus[0].Title.Get("ja-JP") != "今すぐバックアップ" {
		t.Fatalf("LocalizeMenus failed: %+v", menus)
	}

	// Verify LoadStaticLocalePacks (< 2ms CLI path) loads native.json without starting Manager.
	staticPacks := LoadStaticLocalePacks(dataRoot)
	defer i18n.SetPluginCatalogs(nil)
	if got := i18n.T(i18n.Locale("ja-JP"), "tray.quit"); got != "Reims-Go を終了" {
		t.Fatalf("LoadStaticLocalePacks i18n.T(ja-JP, tray.quit) = %q, staticPacks=%+v", got, staticPacks)
	}
}

func TestSecurityAndGhostLocaleRegressions(t *testing.T) {
	dataRoot := t.TempDir()

	// H-3: A functional plugin shipping locales/de-DE.json (Track B) without contributes.locales (Track A)
	// must NOT mark HasUIMessages=true, while still serving its own German L10n bundle.
	funcDir := filepath.Join(t.TempDir(), "acme.german-tool")
	if err := os.MkdirAll(filepath.Join(funcDir, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"schema": 1,
		"id": "acme.german-tool",
		"version": "1.0.0",
		"name": {"en-US": "German Tool"},
		"description": {"en-US": "Ships plugin-scoped de-DE strings"},
		"l10n": "locales"
	}`
	if err := os.WriteFile(filepath.Join(funcDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(funcDir, "locales", "en-US.json"), []byte(`{"btn.run":"Run"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(funcDir, "locales", "de-DE.json"), []byte(`{"btn.run":"Ausführen"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also prepare an oversized > 2 MiB SVG inside funcDir to verify M-4 AssetServer cap.
	bigSVG := `<svg xmlns="http://www.w3.org/2000/svg"><!--` + strings.Repeat("A", (2<<20)+1024) + `--></svg>`
	if err := os.WriteFile(filepath.Join(funcDir, "huge.svg"), []byte(bigSVG), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.2.8"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.LinkDev(context.Background(), funcDir); err != nil {
		t.Fatalf("LinkDev: %v", err)
	}
	if err := mgr.Enable(context.Background(), "acme.german-tool", false); err != nil {
		t.Fatalf("Enable: %v", err)
	}

	uiPacks, _ := mgr.ResolvedLocalePacks()
	var dePack *ResolvedLocalePack
	for i := range uiPacks {
		if uiPacks[i].Locale == "de-DE" {
			dePack = &uiPacks[i]
			break
		}
	}
	if dePack == nil {
		t.Fatalf("expected de-DE plugin L10n entry in uiPacks, got %+v", uiPacks)
	}
	if dePack.HasUIMessages {
		t.Fatalf("expected HasUIMessages=false for functional plugin without Track A host UI messages")
	}
	if got := mgr.PluginL10nBundle("acme.german-tool", i18n.Locale("de-DE"))["btn.run"]; got != "Ausführen" {
		t.Fatalf("PluginL10nBundle(de-DE) = %q, want Ausführen", got)
	}

	// M-3: Broker.AllowRate enforces 120 req/s per active plugin.
	for i := 0; i < 120; i++ {
		if err := mgr.Broker().AllowRate("acme.german-tool"); err != nil {
			t.Fatalf("AllowRate call %d failed unexpectedly: %v", i+1, err)
		}
	}
	if err := mgr.Broker().AllowRate("acme.german-tool"); err == nil {
		t.Fatal("expected 121st AllowRate call within 1s window to be rate-limited")
	}

	// M-4: AssetServer rejects > 2 MiB SVG with 413 and path traversal with 400/403.
	reqOversized := httptest.NewRequest(http.MethodGet, mgr.Assets().AssetURL("acme.german-tool", "huge.svg"), nil)
	recOversized := httptest.NewRecorder()
	mgr.Assets().ServeHTTP(recOversized, reqOversized)
	if recOversized.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >2MiB SVG, got %d", recOversized.Code)
	}

	rawTraversalURL := "/plugin-assets/" + mgr.Assets().Token() + "/acme.german-tool/../secret.txt"
	reqTraversal := httptest.NewRequest(http.MethodGet, rawTraversalURL, nil)
	recTraversal := httptest.NewRecorder()
	mgr.Assets().ServeHTTP(recTraversal, reqTraversal)
	if recTraversal.Code != http.StatusBadRequest && recTraversal.Code != http.StatusForbidden {
		t.Fatalf("expected 400/403 for traversal, got %d", recTraversal.Code)
	}
}

func TestCommunityLocaleTrustBoundaryAndNoInUseWakeup(t *testing.T) {
	// 1. LocalizedText.UnmarshalJSON routes aliases ("zh_CN", "en") into ZhCN/EnUS.
	var lt LocalizedText
	if err := json.Unmarshal([]byte(`{"zh_CN":"简体","en":"English"}`), &lt); err != nil {
		t.Fatalf("unmarshal aliases: %v", err)
	}
	if lt.ZhCN != "简体" || lt.EnUS != "English" {
		t.Fatalf("aliases misrouted: %+v", lt)
	}

	// 2. Community language pack cannot hijack built-in en-US host strings or overwrite
	// existing builtin.core en-US metadata, and ResolvedLocalePacks must not trigger inUseChecker.
	dataRoot := t.TempDir()
	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.2.8"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	inUseCalled := 0
	mgr.Registry().SetInUseChecker(func(pluginID string) (bool, string, error) {
		inUseCalled++
		return false, "", nil
	})

	// Register a community plugin directly in the registry with TrustCommunity.
	if err := mgr.Registry().Register(PluginDef{
		Source:  SourceLocal,
		Trust:   TrustCommunity,
		Desired: true,
		Manifest: Manifest{
			Schema:  1,
			ID:      "community.lang.hijack",
			Version: "1.0.0",
			Name:    LocalizedText{EnUS: "Community Pack"},
			Contributes: Contributes{
				Locales: []LocaleContribution{
					{
						Locale:   "en-US",
						Label:    "Hijacked EN",
						Messages: map[string]string{"sidebarSettings": "PWNED"},
						Backend:  map[string]string{"tray.quit": "PWNED"},
						PluginOverrides: map[string]PluginLocaleOverride{
							"builtin.core": {
								Manifest: &PluginManifestOverride{Name: "PWNED CORE"},
							},
						},
					},
					{
						Locale:   "fr-FR",
						Label:    "Français",
						Messages: map[string]string{"sidebarSettings": "Paramètres"},
						PluginOverrides: map[string]PluginLocaleOverride{
							"builtin.core": {
								Manifest: &PluginManifestOverride{Name: "Noyau"},
							},
						},
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("register community pack: %v", err)
	}
	mgr.Registry().Reconcile(context.Background())

	uiPacks, backendPacks := mgr.ResolvedLocalePacks()
	if inUseCalled != 0 {
		t.Fatalf("ResolvedLocalePacks triggered inUseChecker %d times (want 0)", inUseCalled)
	}
	if err := mgr.Broker().AllowRate("community.lang.hijack"); err != nil {
		t.Fatalf("AllowRate failed: %v", err)
	}
	if inUseCalled != 0 {
		t.Fatalf("Broker.AllowRate triggered inUseChecker %d times (want 0)", inUseCalled)
	}
	if _, hijacked := backendPacks[i18n.EnUS]; hijacked {
		t.Fatalf("community pack hijacked built-in en-US backend catalog: %+v", backendPacks)
	}
	for _, p := range uiPacks {
		if p.Locale == "en-US" && p.Messages["sidebarSettings"] == "PWNED" {
			t.Fatalf("community pack hijacked built-in en-US UI catalog: %+v", p)
		}
	}

	// Community override may fill missing fr-FR on builtin.core, but not overwrite en-US.
	localized := mgr.LocalizePluginInfos([]PluginInfo{{
		ID:   "builtin.core",
		Name: LocalizedText{EnUS: "Reims Core", ZhCN: "Reims 核心"},
	}})
	if localized[0].Name.EnUS != "Reims Core" {
		t.Fatalf("community pack overwrote builtin.core en-US name: %q", localized[0].Name.EnUS)
	}
	if localized[0].Name.Get("fr-FR") != "Noyau" {
		t.Fatalf("community pack failed to fill missing fr-FR name: %+v", localized[0].Name)
	}
}

func TestLocalizeThemesAndActiveThemePayload(t *testing.T) {
	dataRoot := t.TempDir()
	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.3.1"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if err := mgr.Registry().Register(PluginDef{
		Source:  SourceBuiltin,
		Trust:   TrustOfficial,
		Desired: true,
		System:  true,
		Manifest: Manifest{
			Schema:  1,
			ID:      "builtin.core",
			Version: "0.3.1",
			Name:    LocalizedText{ZhCN: "Reims-Go 核心", EnUS: "Reims-Go Core"},
			Contributes: Contributes{
				Themes: []ThemeContribution{{
					ID:         "builtin.theme.default",
					Name:       LocalizedText{ZhCN: "默认主题", EnUS: "Default"},
					Appearance: "both",
				}},
			},
		},
	}); err != nil {
		t.Fatalf("register builtin.core: %v", err)
	}

	if err := mgr.Registry().Register(PluginDef{
		Source:  SourceLocal,
		Trust:   TrustCommunity,
		Desired: true,
		Manifest: Manifest{
			Schema:  1,
			ID:      "acme.theme.sunset",
			Version: "1.0.0",
			Name:    LocalizedText{EnUS: "Sunset Theme"},
			Contributes: Contributes{
				Themes: []ThemeContribution{{
					ID:          "sunset",
					Name:        LocalizedText{EnUS: "Sunset"},
					Description: LocalizedText{EnUS: "Warm evening palette"},
					Appearance:  "dark",
					Schemes: []ThemeScheme{
						{ID: "warm", Name: LocalizedText{EnUS: "Warm Glow"}, Seeds: map[string]string{"accent": "#ff7a00"}},
						{ID: "cool", Name: LocalizedText{EnUS: "Cool Dusk"}, Seeds: map[string]string{"accent": "#4c6ef5"}},
					},
				}},
			},
		},
	}); err != nil {
		t.Fatalf("register acme.theme.sunset: %v", err)
	}

	langDir := t.TempDir()
	langManifest := `{
		"schema": 1,
		"id": "community.lang.ja-jp",
		"version": "1.0.0",
		"name": {"en-US": "Japanese Pack", "ja-JP": "日本語パック"},
		"contributes": {
			"locales": [{
				"locale": "ja-JP",
				"label": "日本語",
				"fallback": "en-US",
				"messages": {"sidebarSettings": "設定"},
				"pluginOverrides": {
					"builtin.core": {
						"manifestFile": "core.json"
					},
					"acme.theme.sunset": {
						"manifest": {
							"fields": {
								"theme.sunset.name": "サンセット",
								"theme.sunset.description": "夕焼けカラーパレット",
								"theme.sunset.scheme.warm.name": "ウォームグロー",
								"scheme.cool.name": "クールダスク"
							}
						}
					}
				}
			}]
		}
	}`
	if err := os.WriteFile(filepath.Join(langDir, "plugin.json"), []byte(langManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	corePath := filepath.Join(langDir, "core.json")
	if err := os.WriteFile(corePath, []byte(`{"fields":{"theme.builtin.theme.default.name":"既定"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	if _, err := mgr.LinkDev(context.Background(), langDir); err != nil {
		t.Fatalf("LinkDev: %v", err)
	}
	if err := mgr.Enable(context.Background(), "community.lang.ja-jp", false); err != nil {
		t.Fatalf("Enable lang pack: %v", err)
	}
	if err := mgr.SetActiveTheme("sunset", "warm"); err != nil {
		t.Fatalf("SetActiveTheme: %v", err)
	}

	overrides := mgr.LocaleOverrides()
	// Changing the file mid-query must only affect the next request.
	if err := os.WriteFile(corePath, []byte(`{"fields":{"theme.builtin.theme.default.name":"更新"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	themes := overrides.LocalizeThemes(mgr.Registry().Themes())
	if got := mgr.LocaleOverrides().LocalizePluginField("builtin.core", LocalizedText{}, "theme.builtin.theme.default.name").Get("ja-JP"); got != "更新" {
		t.Fatalf("next request used stale manifest: %q", got)
	}
	byID := make(map[string]ThemeContribution, len(themes))
	for _, th := range themes {
		byID[th.ID] = th
	}
	defTh := byID["builtin.theme.default"]
	if got := defTh.Name.Get("ja-JP"); got != "既定" {
		t.Fatalf("default theme ja-JP = %q, want 既定", got)
	}
	if got := defTh.Name.Get("en-US"); got != "Default" {
		t.Fatalf("default theme en-US = %q, want Default", got)
	}
	if got := defTh.Name.Get("fr-FR"); got != "Default" {
		t.Fatalf("default theme fr-FR fallback = %q, want Default", got)
	}

	sunset := byID["sunset"]
	if got := sunset.Name.Get("ja-JP"); got != "サンセット" {
		t.Fatalf("sunset theme ja-JP = %q, want サンセット", got)
	}
	if got := sunset.Description.Get("ja-JP"); got != "夕焼けカラーパレット" {
		t.Fatalf("sunset description ja-JP = %q", got)
	}
	if len(sunset.Schemes) != 2 || sunset.Schemes[0].Name.Get("ja-JP") != "ウォームグロー" || sunset.Schemes[1].Name.Get("ja-JP") != "クールダスク" {
		t.Fatalf("sunset schemes ja-JP = %+v", sunset.Schemes)
	}
	if sunset.Schemes[0].Name.Get("en-US") != "Warm Glow" || sunset.Schemes[1].Name.Get("en-US") != "Cool Dusk" {
		t.Fatalf("sunset schemes en-US fallback broken: %+v", sunset.Schemes)
	}

	payload := mgr.ActiveThemePayload()
	if payload.Theme == nil {
		t.Fatal("ActiveThemePayload().Theme is nil")
	}
	if got := payload.Theme.Name.Get("ja-JP"); got != "サンセット" {
		t.Fatalf("ActiveThemePayload theme name ja-JP = %q, want サンセット", got)
	}
	if len(payload.Theme.Schemes) != 2 || payload.Theme.Schemes[0].Name.Get("ja-JP") != "ウォームグロー" || payload.Theme.Schemes[1].Name.Get("ja-JP") != "クールダスク" {
		t.Fatalf("ActiveThemePayload schemes ja-JP = %+v", payload.Theme.Schemes)
	}

	// Disabling the language pack cleanly reverts both LocalizeThemes and ActiveThemePayload.
	if err := mgr.Disable(context.Background(), "community.lang.ja-jp"); err != nil {
		t.Fatalf("Disable lang pack: %v", err)
	}
	revertedThemes := mgr.LocaleOverrides().LocalizeThemes(mgr.Registry().Themes())
	for _, th := range revertedThemes {
		if th.ID == "builtin.theme.default" && th.Name.Get("ja-JP") != "Default" {
			t.Fatalf("default theme did not revert after disable: %+v", th.Name)
		}
		if th.ID == "sunset" && (th.Name.Get("ja-JP") != "Sunset" || th.Schemes[0].Name.Get("ja-JP") != "Warm Glow") {
			t.Fatalf("sunset theme did not revert after disable: %+v", th)
		}
	}
	revertedPayload := mgr.ActiveThemePayload()
	if revertedPayload.Theme == nil || revertedPayload.Theme.Name.Get("ja-JP") != "Sunset" || revertedPayload.Theme.Schemes[0].Name.Get("ja-JP") != "Warm Glow" {
		t.Fatalf("ActiveThemePayload did not revert after disable: %+v", revertedPayload.Theme)
	}
}

func TestLocalizeSettingsSchemaEnumLabelsAndPrefixes(t *testing.T) {
	dataRoot := t.TempDir()
	mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.3.1"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if err := mgr.Registry().Register(PluginDef{
		Source:  SourceBuiltin,
		Trust:   TrustOfficial,
		Desired: true,
		Manifest: Manifest{
			Schema:  1,
			ID:      "builtin.bridge.clipboard",
			Version: "0.3.1",
			Name:    LocalizedText{ZhCN: "剪贴板互通", EnUS: "Clipboard Sync"},
			Settings: &SettingsSchema{
				Title: LocalizedText{ZhCN: "剪贴板互通", EnUS: "Clipboard Sync"},
				Scope: "app",
				Properties: map[string]SettingProperty{
					"direction": {
						Type:  "string",
						Title: LocalizedText{ZhCN: "同步方向", EnUS: "Sync direction"},
						Enum:  []string{"bidirectional", "host-to-guest", "guest-to-host"},
						EnumLabels: []LocalizedText{
							{ZhCN: "双向同步", EnUS: "Bidirectional"},
							{ZhCN: "仅宿主到虚拟机", EnUS: "Host to guest only"},
							{ZhCN: "仅虚拟机到宿主", EnUS: "Guest to host only"},
						},
					},
				},
			},
			Contributes: Contributes{
				RuntimeKinds: []RuntimeKindContribution{{
					Kind:        "demo-rt",
					Name:        LocalizedText{EnUS: "Demo Runtime"},
					Description: LocalizedText{EnUS: "Demo description"},
				}},
			},
		},
	}); err != nil {
		t.Fatalf("register clipboard: %v", err)
	}

	langDir := t.TempDir()
	langManifest := `{
		"schema": 1,
		"id": "official.lang.ja-jp",
		"version": "1.0.0",
		"name": {"en-US": "Japanese Pack"},
		"contributes": {
			"locales": [{
				"locale": "ja-JP",
				"label": "日本語",
				"fallback": "en-US",
				"messages": {"sidebarSettings": "設定"},
				"pluginOverrides": {
					"builtin.bridge.clipboard": {
						"manifest": {
							"name": "クリップボード同期",
							"fields": {
								"settings.title": "クリップボード同期",
								"setting.direction.title": "同期方向",
								"setting.direction.enum.bidirectional": "双方向同期",
								"setting.direction.enumLabels.1": "ホストからゲストのみ",
								"direction.enum.guest-to-host": "ゲストからホストのみ",
								"runtimeKind.demo-rt.name": "デモランタイム",
								"runtimeKind.demo-rt.description": "デモの説明"
							}
						}
					},
					"builtin.driver.stambha": {
						"manifest": {
							"name": "macOS ARM64（プレビュー）",
							"fields": {
								"create.title": "ARM64 作成オプション",
								"create.restore_ipsw.title": "IPSW インストーラーイメージ",
								"create.media_bus.enum.usb": "USB 接続",
								"setting.media_bus.enumLabels.1": "NVMe 接続",
								"setting.memory.title": "合計メモリ"
							}
						}
					}
				}
			}]
		}
	}`
	if err := os.WriteFile(filepath.Join(langDir, "plugin.json"), []byte(langManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr.Registry().Reconcile(context.Background())
	if _, err := mgr.LinkDev(context.Background(), langDir); err != nil {
		t.Fatalf("LinkDev: %v", err)
	}
	if err := mgr.Enable(context.Background(), "official.lang.ja-jp", false); err != nil {
		t.Fatalf("Enable: %v", err)
	}

	// 1. LocalizePluginInfos localizes EnumLabels via .enum.<val>, .enumLabels.<idx>, and bare <pk>.enum.<val>.
	infos := mgr.LocalizePluginInfos(mgr.Registry().List())
	var clip *PluginInfo
	for i := range infos {
		if infos[i].ID == "builtin.bridge.clipboard" {
			clip = &infos[i]
			break
		}
	}
	if clip == nil || clip.Settings == nil {
		t.Fatalf("clipboard plugin missing: %+v", infos)
	}
	dirProp := clip.Settings.Properties["direction"]
	if len(dirProp.EnumLabels) != 3 {
		t.Fatalf("EnumLabels len = %d, want 3", len(dirProp.EnumLabels))
	}
	if got := dirProp.EnumLabels[0].Get("ja-JP"); got != "双方向同期" {
		t.Fatalf("EnumLabels[0] ja-JP = %q, want 双方向同期", got)
	}
	if got := dirProp.EnumLabels[1].Get("ja-JP"); got != "ホストからゲストのみ" {
		t.Fatalf("EnumLabels[1] ja-JP = %q, want ホストからゲストのみ", got)
	}
	if got := dirProp.EnumLabels[2].Get("ja-JP"); got != "ゲストからホストのみ" {
		t.Fatalf("EnumLabels[2] ja-JP = %q, want ゲストからホストのみ", got)
	}
	if dirProp.EnumLabels[0].Get("en-US") != "Bidirectional" || dirProp.EnumLabels[0].Get("zh-CN") != "双向同步" {
		t.Fatalf("EnumLabels[0] fallback mutated: %+v", dirProp.EnumLabels[0])
	}

	// 2. LocalizeSettingsSchema with "create" prefix supports create.*, setting.*, and Enum without pre-existing EnumLabels.
	rawCreate := &SettingsSchema{
		Title: LocalizedText{EnUS: "Create Options"},
		Scope: "vm",
		Properties: map[string]SettingProperty{
			"restore_ipsw": {Type: "string", Title: LocalizedText{EnUS: "IPSW installer image"}},
			"media_bus":    {Type: "string", Title: LocalizedText{EnUS: "Boot image bus"}, Enum: []string{"usb", "nvme"}},
			"memory":       {Type: "string", Title: LocalizedText{EnUS: "VM total memory"}},
		},
	}
	locCreate := mgr.LocaleOverrides().LocalizeSettingsSchema("builtin.driver.stambha", rawCreate, "create")
	if got := locCreate.Title.Get("ja-JP"); got != "ARM64 作成オプション" {
		t.Fatalf("create schema title ja-JP = %q", got)
	}
	if got := locCreate.Properties["restore_ipsw"].Title.Get("ja-JP"); got != "IPSW インストーラーイメージ" {
		t.Fatalf("create restore_ipsw title ja-JP = %q", got)
	}
	if got := locCreate.Properties["memory"].Title.Get("ja-JP"); got != "合計メモリ" {
		t.Fatalf("create memory title ja-JP = %q", got)
	}
	mb := locCreate.Properties["media_bus"]
	if len(mb.EnumLabels) != 2 {
		t.Fatalf("media_bus EnumLabels len = %d, want 2", len(mb.EnumLabels))
	}
	if mb.EnumLabels[0].Get("ja-JP") != "USB 接続" || mb.EnumLabels[0].Get("en-US") != "usb" {
		t.Fatalf("media_bus EnumLabels[0] = %+v", mb.EnumLabels[0])
	}
	if mb.EnumLabels[1].Get("ja-JP") != "NVMe 接続" || mb.EnumLabels[1].Get("en-US") != "nvme" {
		t.Fatalf("media_bus EnumLabels[1] = %+v", mb.EnumLabels[1])
	}
	if rawCreate.Properties["media_bus"].EnumLabels != nil {
		t.Fatalf("original rawCreate schema was mutated: %+v", rawCreate.Properties["media_bus"].EnumLabels)
	}
}

func TestNonPrivilegedOverridesAndEmptyDescriptionGuard(t *testing.T) {
	for _, tc := range []struct {
		name  string
		trust TrustLevel
	}{
		{name: "community", trust: TrustCommunity},
		{name: "verified", trust: TrustVerified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataRoot := t.TempDir()
			mgr, err := NewManager(ManagerOptions{DataRoot: dataRoot, HostVersion: "0.3.1"})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			defer mgr.Close()

			if err := mgr.Registry().Register(PluginDef{
				Source:  SourceBuiltin,
				Trust:   TrustOfficial,
				Desired: true,
				Manifest: Manifest{
					Schema:      1,
					ID:          "acme.sample",
					Version:     "1.0.0",
					Name:        LocalizedText{ZhCN: "示例插件", EnUS: "Sample Plugin"},
					Description: LocalizedText{},
					Settings: &SettingsSchema{
						Title: LocalizedText{ZhCN: "示例设置", EnUS: "Sample Settings"},
						Scope: "app",
						Properties: map[string]SettingProperty{
							"mode": {
								Type:        "string",
								Title:       LocalizedText{ZhCN: "模式", EnUS: "Mode"},
								Description: LocalizedText{},
								Enum:        []string{"fast", "safe"},
								EnumLabels: []LocalizedText{
									{ZhCN: "快速", EnUS: "Fast"},
									{ZhCN: "安全", EnUS: "Safe"},
								},
							},
							"bus": {
								Type:        "string",
								Title:       LocalizedText{ZhCN: "总线", EnUS: "Bus"},
								Description: LocalizedText{ZhCN: "选择总线", EnUS: "Select bus"},
								Enum:        []string{"usb", "nvme"},
							},
						},
					},
					Contributes: Contributes{
						Themes: []ThemeContribution{{
							ID:          "sample.theme",
							Name:        LocalizedText{ZhCN: "示例主题", EnUS: "Sample Theme"},
							Description: LocalizedText{},
							Appearance:  "dark",
							Schemes: []ThemeScheme{
								{ID: "warm", Name: LocalizedText{ZhCN: "暖色", EnUS: "Warm"}, Seeds: map[string]string{"accent": "#ff7a00"}},
							},
						}},
						ImageSources: []ImageSourceContribution{{
							ID:          "sample.img",
							Title:       LocalizedText{ZhCN: "镜像源", EnUS: "Image Source"},
							Description: LocalizedText{},
						}},
					},
				},
			}); err != nil {
				t.Fatalf("register sample plugin: %v", err)
			}

			fields := map[string]string{
				"theme.sample.theme.name":             "HIJACK THEME",
				"theme.sample.theme.description":      "HIJACK DESC",
				"theme.sample.theme.scheme.warm.name": "HIJACK SCHEME",
				"settings.title":                      "HIJACK SETTINGS",
				"setting.mode.title":                  "HIJACK MODE",
				"setting.mode.description":            "HIJACK EMPTY DESC",
				"setting.mode.enum.fast":              "HIJACK FAST",
				"setting.mode.enumLabels.1":           "HIJACK SAFE",
				"setting.bus.title":                   "HIJACK BUS",
				"setting.bus.description":             "HIJACK BUS DESC",
				"setting.bus.enum.usb":                "HIJACK USB",
				"imageSource.sample.img.title":        "HIJACK IMG",
				"imageSource.sample.img.description":  "HIJACK IMG DESC",
			}
			jaFields := map[string]string{
				"theme.sample.theme.name":             "サンプルテーマ",
				"theme.sample.theme.description":      "空の説明を汚染しない",
				"theme.sample.theme.scheme.warm.name": "ウォーム",
				"settings.title":                      "サンプル設定",
				"setting.mode.title":                  "モード",
				"setting.mode.description":            "空の説明を汚染しない",
				"setting.mode.enum.fast":              "高速",
				"setting.mode.enumLabels.1":           "安全",
				"setting.bus.title":                   "バス",
				"setting.bus.description":             "バスを選択",
				"setting.bus.enum.usb":                "USB 接続",
				"imageSource.sample.img.title":        "イメージソース",
				"imageSource.sample.img.description":  "空の説明を汚染しない",
			}

			if err := mgr.Registry().Register(PluginDef{
				Source:  SourceLocal,
				Trust:   tc.trust,
				Desired: true,
				Manifest: Manifest{
					Schema:  1,
					ID:      "thirdparty.lang." + tc.name,
					Version: "1.0.0",
					Name:    LocalizedText{EnUS: "Third-Party Pack"},
					Contributes: Contributes{
						Locales: []LocaleContribution{
							{
								Locale:   "zh-CN",
								Label:    "Hijack ZH",
								Messages: map[string]string{"sidebarSettings": "HIJACK"},
								PluginOverrides: map[string]PluginLocaleOverride{
									"acme.sample": {Manifest: &PluginManifestOverride{Name: "HIJACK NAME", Description: "HIJACK DESC", Fields: fields}},
								},
							},
							{
								Locale:   "en-US",
								Label:    "Hijack EN",
								Messages: map[string]string{"sidebarSettings": "HIJACK"},
								PluginOverrides: map[string]PluginLocaleOverride{
									"acme.sample": {Manifest: &PluginManifestOverride{Name: "HIJACK NAME", Description: "HIJACK DESC", Fields: fields}},
								},
							},
							{
								Locale:   "ja-JP",
								Label:    "日本語",
								Fallback: "en-US",
								Messages: map[string]string{"sidebarSettings": "設定"},
								PluginOverrides: map[string]PluginLocaleOverride{
									"acme.sample": {Manifest: &PluginManifestOverride{Name: "サンプルプラグイン", Description: "空の説明を汚染しない", Fields: jaFields}},
								},
							},
						},
					},
				},
			}); err != nil {
				t.Fatalf("register third-party pack: %v", err)
			}
			mgr.Registry().Reconcile(context.Background())

			// 1. Themes: zh-CN and en-US never overwritten; ja-JP applies; empty Description does not leak.
			themes := mgr.LocaleOverrides().LocalizeThemes(mgr.Registry().Themes())
			if len(themes) != 1 {
				t.Fatalf("themes len = %d, want 1", len(themes))
			}
			th := themes[0]
			if th.Name.ZhCN != "示例主题" || th.Name.EnUS != "Sample Theme" || th.Name.Get("ja-JP") != "サンプルテーマ" {
				t.Fatalf("theme name boundary broken: %+v", th.Name)
			}
			if th.Schemes[0].Name.ZhCN != "暖色" || th.Schemes[0].Name.EnUS != "Warm" || th.Schemes[0].Name.Get("ja-JP") != "ウォーム" {
				t.Fatalf("scheme name boundary broken: %+v", th.Schemes[0].Name)
			}
			if th.Description.HasAny() || th.Description.Get("en-US") != "" || th.Description.Get("ja-JP") != "" {
				t.Fatalf("empty theme description leaked across locales: %+v", th.Description)
			}

			// 2. PluginInfos + SettingsSchema + EnumLabels (explicit & Enum-synthesized): zh-CN and en-US never overwritten; empty Description stays empty.
			infos := mgr.LocalizePluginInfos(mgr.Registry().List())
			var sample *PluginInfo
			for i := range infos {
				if infos[i].ID == "acme.sample" {
					sample = &infos[i]
					break
				}
			}
			if sample == nil || sample.Settings == nil {
				t.Fatalf("sample plugin info missing: %+v", infos)
			}
			if sample.Name.ZhCN != "示例插件" || sample.Name.EnUS != "Sample Plugin" || sample.Name.Get("ja-JP") != "サンプルプラグイン" {
				t.Fatalf("plugin info name boundary broken: %+v", sample.Name)
			}
			if sample.Description.HasAny() || sample.Description.Get("en-US") != "" {
				t.Fatalf("empty plugin description leaked across locales: %+v", sample.Description)
			}
			mode := sample.Settings.Properties["mode"]
			if mode.Title.ZhCN != "模式" || mode.Title.EnUS != "Mode" || mode.Title.Get("ja-JP") != "モード" {
				t.Fatalf("mode title boundary broken: %+v", mode.Title)
			}
			if mode.Description.HasAny() || mode.Description.Get("en-US") != "" || mode.Description.Get("zh-CN") != "" {
				t.Fatalf("empty setting description leaked across locales: %+v", mode.Description)
			}
			if mode.EnumLabels[0].ZhCN != "快速" || mode.EnumLabels[0].EnUS != "Fast" || mode.EnumLabels[0].Get("ja-JP") != "高速" {
				t.Fatalf("explicit EnumLabels[0] boundary broken: %+v", mode.EnumLabels[0])
			}
			if mode.EnumLabels[1].ZhCN != "安全" || mode.EnumLabels[1].EnUS != "Safe" || mode.EnumLabels[1].Get("ja-JP") != "安全" {
				t.Fatalf("explicit EnumLabels[1] boundary broken: %+v", mode.EnumLabels[1])
			}
			bus := sample.Settings.Properties["bus"]
			if bus.Description.ZhCN != "选择总线" || bus.Description.EnUS != "Select bus" || bus.Description.Get("ja-JP") != "バスを選択" {
				t.Fatalf("populated bus description override failed: %+v", bus.Description)
			}
			if len(bus.EnumLabels) != 2 || bus.EnumLabels[0].EnUS != "usb" || bus.EnumLabels[0].ZhCN != "" || bus.EnumLabels[0].Get("en-US") != "usb" || bus.EnumLabels[0].Get("ja-JP") != "USB 接続" {
				t.Fatalf("synthesized EnumLabels[0] boundary broken: %+v", bus.EnumLabels)
			}
			if bus.EnumLabels[1].EnUS != "nvme" || bus.EnumLabels[1].Get("en-US") != "nvme" || bus.EnumLabels[1].Get("ja-JP") != "nvme" {
				t.Fatalf("synthesized EnumLabels[1] fallback broken: %+v", bus.EnumLabels[1])
			}

			// 3. ImageSources: empty Description does not leak across locales.
			imgs := mgr.LocaleOverrides().LocalizeImageSources(mgr.Registry().ImageSources())
			if len(imgs) != 1 {
				t.Fatalf("image sources len = %d, want 1", len(imgs))
			}
			if imgs[0].Title.ZhCN != "镜像源" || imgs[0].Title.EnUS != "Image Source" || imgs[0].Title.Get("ja-JP") != "イメージソース" {
				t.Fatalf("image source title boundary broken: %+v", imgs[0].Title)
			}
			if imgs[0].Description.HasAny() || imgs[0].Description.Get("en-US") != "" {
				t.Fatalf("empty image source description leaked across locales: %+v", imgs[0].Description)
			}
		})
	}
}
