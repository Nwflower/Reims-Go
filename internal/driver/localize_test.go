package driver

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestLocalizeSummariesTrustBoundaryAndEmptyDescriptionGuard(t *testing.T) {
	for _, tc := range []struct {
		name  string
		trust plugin.TrustLevel
	}{
		{name: "community", trust: plugin.TrustCommunity},
		{name: "verified", trust: plugin.TrustVerified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, err := plugin.NewManager(plugin.ManagerOptions{
				DataRoot:    t.TempDir(),
				HostVersion: "0.3.1",
			})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			defer mgr.Close()

			hijackFields := map[string]string{
				"driver.builtin.driver.stambha.name": "HIJACK DRIVER",
				"create.title":                       "HIJACK CREATE",
				"create.disk_bus.title":              "HIJACK BUS",
				"create.disk_bus.description":        "HIJACK EMPTY DESC",
				"create.disk_bus.enum.usb":           "HIJACK USB",
				"setting.mode.title":                 "HIJACK MODE",
				"setting.mode.enum.fast":             "HIJACK FAST",
			}
			jaFields := map[string]string{
				"driver.builtin.driver.stambha.name": "macOS ARM64（日本語）",
				"create.title":                       "ARM64 作成設定",
				"create.disk_bus.title":              "ディスクバス",
				"create.disk_bus.description":        "空の説明を汚染しない",
				"create.disk_bus.enum.usb":           "USB 接続",
				"setting.mode.title":                 "動作モード",
				"setting.mode.enum.fast":             "高速",
			}

			if err := mgr.Registry().Register(plugin.PluginDef{
				Source:  plugin.SourceLocal,
				Trust:   tc.trust,
				Desired: true,
				Manifest: plugin.Manifest{
					Schema:  1,
					ID:      "thirdparty.lang." + tc.name,
					Version: "1.0.0",
					Name:    plugin.LocalizedText{EnUS: "Third-Party Pack"},
					Contributes: plugin.Contributes{
						Locales: []plugin.LocaleContribution{
							{
								Locale:   "zh-CN",
								Label:    "Hijack ZH",
								Messages: map[string]string{"sidebarSettings": "HIJACK"},
								PluginOverrides: map[string]plugin.PluginLocaleOverride{
									BuiltinStambhaDriverID: {Manifest: &plugin.PluginManifestOverride{Name: "HIJACK ZH", Fields: hijackFields}},
								},
							},
							{
								Locale:   "en-US",
								Label:    "Hijack EN",
								Messages: map[string]string{"sidebarSettings": "HIJACK"},
								PluginOverrides: map[string]plugin.PluginLocaleOverride{
									BuiltinStambhaDriverID: {Manifest: &plugin.PluginManifestOverride{Name: "HIJACK EN", Fields: hijackFields}},
								},
							},
							{
								Locale:   "ja-JP",
								Label:    "日本語",
								Fallback: "en-US",
								Messages: map[string]string{"sidebarSettings": "設定"},
								PluginOverrides: map[string]plugin.PluginLocaleOverride{
									BuiltinStambhaDriverID: {Manifest: &plugin.PluginManifestOverride{Name: "macOS ARM64（プレビュー）", Fields: jaFields}},
								},
							},
						},
					},
				},
			}); err != nil {
				t.Fatalf("register lang pack: %v", err)
			}
			mgr.Registry().Reconcile(context.Background())

			orig := []DriverSummary{{
				ID:   BuiltinStambhaDriverID,
				Name: plugin.LocalizedText{ZhCN: "macOS ARM64（预览）", EnUS: "macOS ARM64 (Preview)"},
				CreateSchema: &plugin.SettingsSchema{
					Title: plugin.LocalizedText{ZhCN: "创建 ARM64 虚拟机", EnUS: "Create ARM64 VM"},
					Scope: "vm",
					Properties: map[string]plugin.SettingProperty{
						"disk_bus": {
							Type:        "string",
							Title:       plugin.LocalizedText{ZhCN: "磁盘总线", EnUS: "Disk bus"},
							Description: plugin.LocalizedText{},
							Enum:        []string{"usb", "nvme"},
						},
					},
				},
				SettingsSchema: &plugin.SettingsSchema{
					Scope: "vm",
					Properties: map[string]plugin.SettingProperty{
						"mode": {
							Type:  "string",
							Title: plugin.LocalizedText{ZhCN: "模式", EnUS: "Mode"},
							Enum:  []string{"fast", "safe"},
							EnumLabels: []plugin.LocalizedText{
								{ZhCN: "快速", EnUS: "Fast"},
								{ZhCN: "安全", EnUS: "Safe"},
							},
						},
					},
				},
			}}

			got := LocalizeSummaries(orig, mgr.LocaleOverrides())
			if len(got) != 1 {
				t.Fatalf("LocalizeSummaries len = %d, want 1", len(got))
			}
			s := got[0]
			if s.Name.ZhCN != "macOS ARM64（预览）" || s.Name.EnUS != "macOS ARM64 (Preview)" || s.Name.Get("ja-JP") != "macOS ARM64（日本語）" {
				t.Fatalf("driver name boundary broken: %+v", s.Name)
			}
			if s.CreateSchema.Title.ZhCN != "创建 ARM64 虚拟机" || s.CreateSchema.Title.EnUS != "Create ARM64 VM" || s.CreateSchema.Title.Get("ja-JP") != "ARM64 作成設定" {
				t.Fatalf("create schema title boundary broken: %+v", s.CreateSchema.Title)
			}
			diskBus := s.CreateSchema.Properties["disk_bus"]
			if diskBus.Title.ZhCN != "磁盘总线" || diskBus.Title.EnUS != "Disk bus" || diskBus.Title.Get("ja-JP") != "ディスクバス" {
				t.Fatalf("disk_bus title boundary broken: %+v", diskBus.Title)
			}
			if diskBus.Description.HasAny() || diskBus.Description.Get("en-US") != "" || diskBus.Description.Get("zh-CN") != "" {
				t.Fatalf("empty disk_bus description leaked across locales: %+v", diskBus.Description)
			}
			if len(diskBus.EnumLabels) != 2 || diskBus.EnumLabels[0].EnUS != "usb" || diskBus.EnumLabels[0].Get("en-US") != "usb" || diskBus.EnumLabels[0].Get("ja-JP") != "USB 接続" {
				t.Fatalf("synthesized disk_bus EnumLabels boundary broken: %+v", diskBus.EnumLabels)
			}
			mode := s.SettingsSchema.Properties["mode"]
			if mode.Title.ZhCN != "模式" || mode.Title.EnUS != "Mode" || mode.Title.Get("ja-JP") != "動作モード" {
				t.Fatalf("settings mode title boundary broken: %+v", mode.Title)
			}
			if mode.EnumLabels[0].ZhCN != "快速" || mode.EnumLabels[0].EnUS != "Fast" || mode.EnumLabels[0].Get("ja-JP") != "高速" {
				t.Fatalf("explicit settings EnumLabels boundary broken: %+v", mode.EnumLabels[0])
			}
			if orig[0].Name.Get("ja-JP") != "macOS ARM64 (Preview)" || orig[0].CreateSchema.Properties["disk_bus"].EnumLabels != nil {
				t.Fatalf("LocalizeSummaries mutated input slice or schema: %+v", orig[0])
			}
		})
	}
}
