package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

type stubLocaleDriver struct {
	id             string
	name           plugin.LocalizedText
	runtimeKind    string
	createSchema   *plugin.SettingsSchema
	settingsSchema *plugin.SettingsSchema
}

func (d *stubLocaleDriver) ID() string                                    { return d.id }
func (d *stubLocaleDriver) DisplayName() plugin.LocalizedText             { return d.name }
func (d *stubLocaleDriver) RuntimeKind() string                           { return d.runtimeKind }
func (d *stubLocaleDriver) RuntimeAPIRange() string                       { return "^1.0.0" }
func (d *stubLocaleDriver) Capabilities() []string                        { return nil }
func (d *stubLocaleDriver) CreateSchema() *plugin.SettingsSchema          { return d.createSchema }
func (d *stubLocaleDriver) SettingsSchema() *plugin.SettingsSchema        { return d.settingsSchema }
func (d *stubLocaleDriver) List(context.Context) ([]driver.VMInfo, error) { return nil, nil }
func (d *stubLocaleDriver) Show(context.Context, string) (driver.VMInfo, error) {
	return driver.VMInfo{}, nil
}
func (d *stubLocaleDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}
func (d *stubLocaleDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *stubLocaleDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (d *stubLocaleDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *stubLocaleDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	return driver.StartResult{}, nil
}
func (d *stubLocaleDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}
func (d *stubLocaleDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}

func TestDesktopDriverSummariesAndPluginUIContributionsLocaleOverrides(t *testing.T) {
	dataRoot := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		Secrets:     testSecretStore(),
		DataRoot:    dataRoot,
		HostVersion: "0.3.1",
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	reg := mgr.Registry()
	stambhaDrv := &stubLocaleDriver{
		id:          driver.BuiltinStambhaDriverID,
		name:        plugin.LocalizedText{ZhCN: "macOS ARM64（预览）", EnUS: "macOS ARM64 (Preview)"},
		runtimeKind: rt.StambhaKind,
		createSchema: &plugin.SettingsSchema{
			Title: plugin.LocalizedText{EnUS: "Create ARM64 VM"},
			Scope: "vm",
			Properties: map[string]plugin.SettingProperty{
				"restore_ipsw": {Type: "string", Title: plugin.LocalizedText{EnUS: "IPSW installer image"}},
				"media_bus":    {Type: "string", Title: plugin.LocalizedText{EnUS: "Boot image bus"}, Enum: []string{"usb", "nvme"}},
				"memory":       {Type: "string", Title: plugin.LocalizedText{EnUS: "VM total memory"}},
			},
		},
		settingsSchema: &plugin.SettingsSchema{
			Scope: "vm",
			Properties: map[string]plugin.SettingProperty{
				"media_bus": {Type: "string", Title: plugin.LocalizedText{EnUS: "Boot image bus"}, Enum: []string{"usb", "nvme"}},
				"memory":    {Type: "string", Title: plugin.LocalizedText{EnUS: "VM total memory"}},
			},
		},
	}
	reimsMacDrv := &stubLocaleDriver{
		id:          driver.BuiltinReimsMacOSDriverID,
		name:        plugin.LocalizedText{ZhCN: "macOS (Reims vGPU)", EnUS: "macOS (Reims vGPU)"},
		runtimeKind: rt.DefaultKind,
	}

	if err := reg.Register(plugin.PluginDef{
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		System:  true,
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      builtin.IDCore,
			Version: "0.3.1",
			Name:    plugin.LocalizedText{ZhCN: "Reims-Go 核心", EnUS: "Reims-Go Core"},
			Contributes: plugin.Contributes{
				Themes: []plugin.ThemeContribution{{
					ID:         builtin.IDThemeDefault,
					Name:       plugin.LocalizedText{ZhCN: "默认主题", EnUS: "Default"},
					Appearance: "both",
				}},
			},
		},
	}); err != nil {
		t.Fatalf("register core: %v", err)
	}
	if err := reg.Register(plugin.PluginDef{
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      driver.BuiltinStambhaDriverID,
			Version: "0.3.1",
			Name:    stambhaDrv.DisplayName(),
		},
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, stambhaDrv.ID(), stambhaDrv)
			return nil
		},
	}); err != nil {
		t.Fatalf("register stambha: %v", err)
	}
	if err := reg.Register(plugin.PluginDef{
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "builtin.guest.macos",
			Version: "0.3.1",
			Name:    plugin.LocalizedText{ZhCN: "macOS 虚拟机支持", EnUS: "macOS VM Support"},
		},
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, reimsMacDrv.ID(), reimsMacDrv)
			return nil
		},
	}); err != nil {
		t.Fatalf("register guest.macos: %v", err)
	}

	reg.Reconcile(context.Background())

	langDir := t.TempDir()
	langManifest := `{
		"schema": 1,
		"id": "community.lang.ja-jp",
		"version": "1.0.0",
		"name": {"en-US": "Japanese Pack"},
		"contributes": {
			"locales": [{
				"locale": "ja-JP",
				"label": "日本語",
				"fallback": "en-US",
				"messages": {"sidebarSettings": "設定"},
				"pluginOverrides": {
					"builtin.core": {
						"manifest": {
							"fields": {
								"theme.builtin.theme.default.name": "既定"
							}
						}
					},
					"builtin.runtime.reims-vgpu": {
						"manifest": {
							"name": "Reims vGPU ランタイム"
						}
					},
					"builtin.driver.stambha": {
						"manifest": {
							"name": "macOS ARM64（プレビュー）",
							"fields": {
								"runtimeKind.stambha-hosted.name": "Stambha ランタイム",
								"create.title": "ARM64 仮想マシンの作成",
								"create.restore_ipsw.title": "IPSW インストーラーイメージ",
								"setting.media_bus.title": "起動イメージバス",
								"setting.media_bus.enum.usb": "USB 接続",
								"setting.memory.title": "仮想マシンの合計メモリ"
							}
						}
					},
					"builtin.guest.macos": {
						"manifest": {
							"name": "macOS 仮想マシンサポート",
							"fields": {
								"driver.builtin.driver.reims-macos.name": "macOS (Reims vGPU・日本語)"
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
	if _, err := mgr.LinkDev(context.Background(), langDir); err != nil {
		t.Fatalf("LinkDev: %v", err)
	}
	if err := mgr.Enable(context.Background(), "community.lang.ja-jp", false); err != nil {
		t.Fatalf("Enable lang pack: %v", err)
	}

	kr := rt.NewKindRegistry()
	if err := kr.Register(rt.KindSpec{
		Kind:     rt.StambhaKind,
		Name:     i18n.LocalizedText{ZhCN: "Stambha 运行时", EnUS: "Stambha Runtime"},
		NameZh:   "Stambha 运行时",
		NameEn:   "Stambha Runtime",
		PluginID: driver.BuiltinStambhaDriverID,
	}); err != nil {
		t.Fatalf("register stambha runtime kind: %v", err)
	}

	router := driver.NewRouter(reg, func() string { return dataRoot })
	a := &App{
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
		driverRouter:     router,
	}
	a.shell.runtimeKinds = kr

	contribs := a.GetPluginUIContributions()

	// 1. Themes localized
	if len(contribs.Themes) != 1 || contribs.Themes[0].Name.Get("ja-JP") != "既定" {
		t.Fatalf("GetPluginUIContributions().Themes = %+v", contribs.Themes)
	}

	// 2. RuntimeKinds localized (and plugin.name does not clobber stambha-hosted runtime kind name)
	rkByKind := make(map[string]rt.KindSpec, len(contribs.RuntimeKinds))
	for _, ks := range contribs.RuntimeKinds {
		rkByKind[ks.Kind] = ks
	}
	if got := rkByKind[rt.DefaultKind].Name.Get("ja-JP"); got != "Reims vGPU ランタイム" {
		t.Fatalf("reims-vgpu runtime kind ja-JP = %q, want Reims vGPU ランタイム", got)
	}
	if got := rkByKind[rt.StambhaKind].Name.Get("ja-JP"); got != "Stambha ランタイム" {
		t.Fatalf("stambha-hosted runtime kind ja-JP = %q, want Stambha ランタイム", got)
	}

	// 3. Drivers localized via desktopDriverSummaries
	drvByID := make(map[string]driver.DriverSummary, len(contribs.Drivers))
	for _, d := range contribs.Drivers {
		drvByID[d.ID] = d
	}
	stambhaSum, ok := drvByID[driver.BuiltinStambhaDriverID]
	if !ok {
		t.Fatalf("stambha driver missing from %+v", contribs.Drivers)
	}
	if got := stambhaSum.Name.Get("ja-JP"); got != "macOS ARM64（プレビュー）" {
		t.Fatalf("stambha driver name ja-JP = %q", got)
	}
	if stambhaSum.CreateSchema == nil {
		t.Fatal("stambha CreateSchema is nil")
	}
	if got := stambhaSum.CreateSchema.Title.Get("ja-JP"); got != "ARM64 仮想マシンの作成" {
		t.Fatalf("stambha CreateSchema.Title ja-JP = %q", got)
	}
	if got := stambhaSum.CreateSchema.Properties["restore_ipsw"].Title.Get("ja-JP"); got != "IPSW インストーラーイメージ" {
		t.Fatalf("stambha CreateSchema restore_ipsw title ja-JP = %q", got)
	}
	if got := stambhaSum.CreateSchema.Properties["memory"].Title.Get("ja-JP"); got != "仮想マシンの合計メモリ" {
		t.Fatalf("stambha CreateSchema memory title ja-JP = %q", got)
	}
	if labels := stambhaSum.CreateSchema.Properties["media_bus"].EnumLabels; len(labels) != 2 || labels[0].Get("ja-JP") != "USB 接続" || labels[0].Get("en-US") != "usb" {
		t.Fatalf("stambha CreateSchema media_bus EnumLabels = %+v", labels)
	}
	if stambhaSum.SettingsSchema == nil || stambhaSum.SettingsSchema.Properties["media_bus"].Title.Get("ja-JP") != "起動イメージバス" {
		t.Fatalf("stambha SettingsSchema not localized: %+v", stambhaSum.SettingsSchema)
	}

	reimsMacSum, ok := drvByID[driver.BuiltinReimsMacOSDriverID]
	if !ok {
		t.Fatalf("reims-macos driver missing from %+v", contribs.Drivers)
	}
	if got := reimsMacSum.Name.Get("ja-JP"); got != "macOS (Reims vGPU・日本語)" {
		t.Fatalf("reims-macos driver name via owner plugin ja-JP = %q", got)
	}

	// Disabling the language pack reverts driver summaries and themes cleanly.
	if err := mgr.Disable(context.Background(), "community.lang.ja-jp"); err != nil {
		t.Fatalf("Disable lang pack: %v", err)
	}
	after := a.desktopDriverSummaries(router)
	for _, d := range after {
		if d.ID == driver.BuiltinStambhaDriverID {
			if d.Name.Get("ja-JP") != "macOS ARM64 (Preview)" {
				t.Fatalf("stambha driver name did not revert: %+v", d.Name)
			}
			if d.CreateSchema.Properties["restore_ipsw"].Title.Get("ja-JP") != "IPSW installer image" {
				t.Fatalf("stambha CreateSchema did not revert: %+v", d.CreateSchema.Properties["restore_ipsw"].Title)
			}
		}
	}
}
