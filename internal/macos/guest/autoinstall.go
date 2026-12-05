package guest

import (
	"context"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

// IDAutoInstall is the official built-in optional plugin providing local-vision
// macOS unattended initial installation. It is enabled by default and leaves
// zero residue when disabled.
const IDAutoInstall = "builtin.macos.autoinstall"

// AutoInstallerIDMacOSLocal is the provider ID contributed by IDAutoInstall.
const AutoInstallerIDMacOSLocal = "macos-local"

// AutoInstallDefinition describes the official built-in macOS auto-install plugin.
func AutoInstallDefinition(ver string, cb builtin.HostCallbacks, desired bool) plugin.PluginDef {
	logPath := ""
	if cb.PluginLogPath != nil {
		logPath = cb.PluginLogPath(IDAutoInstall)
	}
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      IDAutoInstall,
			Version: ver,
			Name:    plugin.LocalizedText{ZhCN: "macOS 自动装机助手", EnUS: "macOS Auto-Install Assistant"},
			Description: plugin.LocalizedText{
				ZhCN: "纯本地视觉定位与声明式状态机驱动的 macOS 初次离线自动安装，截屏不出本机",
				EnUS: "Offline macOS unattended initial installation driven by local OCR, vision probes, and a declarative state machine with zero cloud APIs",
			},
			Publisher: "Reims-Go",
			License:   "Apache-2.0",
			Platforms: []string{"windows-x64"},
			Requires: []plugin.ServiceRequirement{
				{Service: builtin.ServiceComputerUse, Version: "^1.0.0"},
			},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID: AutoInstallerIDMacOSLocal,
					Title: plugin.LocalizedText{
						ZhCN: "macOS 本地视觉自动安装",
						EnUS: "macOS Local-Vision Auto-Install",
					},
					Description: plugin.LocalizedText{
						ZhCN: "从恢复环境终端、跨重启安装等待、退出恢复并重启到设置助理全程自动推进至可用桌面",
						EnUS: "Automates Recovery terminal install, cross-reboot monitoring, exit recovery, and Setup Assistant to usable desktop",
					},
					GuestFamilies:            []string{"macos"},
					RequiresOfflineInstaller: true,
					SecretSetting:            "account_password",
				}},
			},
			Permissions: []string{
				"vm:read",
				"log:read",
				"vm:control",
				"vm:screen",
				"qmp:write",
				"ui:notify",
				"task:progress",
				"fs:plugin_data",
				"net:https://modelscope.cn",
				"net:https://hf-mirror.com",
				"net:https://github.com",
				"net:https://objects.githubusercontent.com",
				"net:https://release-assets.githubusercontent.com",
			},
			Settings: &plugin.SettingsSchema{
				Title: plugin.LocalizedText{ZhCN: "macOS 自动装机", EnUS: "macOS Auto-Install"},
				Scope: "both",
				Order: []string{"ocr_backend", "custom_ocr_mirror"},
				Properties: map[string]plugin.SettingProperty{
					"account_password": {
						Type:  "string",
						Title: plugin.LocalizedText{ZhCN: "新建账户密码（装机专用）", EnUS: "Account password (install only)"},
						Description: plugin.LocalizedText{
							ZhCN: "由 Windows DPAPI 加密保护，仅经宿主密文键入账户表单，默认进桌面后自动清除",
							EnUS: "Protected by Windows DPAPI, typed only through host secret injection, and cleared after desktop arrival by default",
						},
						Secret: true,
						Scope:  "vm",
					},
					"ocr_backend": {
						Type:  "string",
						Title: plugin.LocalizedText{ZhCN: "本地 OCR 后端", EnUS: "Local OCR backend"},
						Description: plugin.LocalizedText{
							ZhCN: "默认优先使用系统内置 Windows OCR，缺少语言包时可切换或下载 RapidOCR ONNX",
							EnUS: "Uses built-in Windows OCR by default, with optional RapidOCR ONNX fallback when a language pack is missing",
						},
						Default: "auto",
						Enum:    []string{"auto", "winocr", "rapidocr"},
						EnumLabels: []plugin.LocalizedText{
							{ZhCN: "自动选择", EnUS: "Automatic"},
							{ZhCN: "Windows 内置 OCR", EnUS: "Windows OCR"},
							{ZhCN: "RapidOCR ONNX", EnUS: "RapidOCR ONNX"},
						},
						Scope:  "app",
						Effect: "immediate",
					},
					"custom_ocr_mirror": {
						Type:  "string",
						Title: plugin.LocalizedText{ZhCN: "RapidOCR 自定义 HTTPS 镜像前缀", EnUS: "Custom HTTPS mirror prefix for RapidOCR"},
						Description: plugin.LocalizedText{
							ZhCN: "可选，内置镜像不可达时用于下载 RapidOCR 备选模型，需经宿主确认并校验 SHA-256",
							EnUS: "Optional HTTPS mirror prefix used to download RapidOCR fallback models after host confirmation and SHA-256 verification",
						},
						Scope:  "app",
						Effect: "immediate",
					},
				},
			},
			DefaultEnabled: true,
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		LogPath: logPath,
		Desired: desired,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			dataDir := ""
			if cb.PluginDataDir != nil {
				dataDir = cb.PluginDataDir(IDAutoInstall)
			}
			var callHost hostclient.CallHostFunc
			if cb.CallHostAPI != nil {
				callHost = func(ctx context.Context, method string, params any, out any) error {
					return cb.CallHostAPI(ctx, IDAutoInstall, method, params, out)
				}
			}
			var getSetting func(vmName, key string) (any, bool)
			if cb.GetSetting != nil {
				getSetting = func(vmName, key string) (any, bool) {
					return cb.GetSetting(IDAutoInstall, vmName, key)
				}
			}
			svc := autoinstall.NewService(autoinstall.ServiceOptions{
				DataDir:    dataDir,
				CallHost:   callHost,
				GetSetting: getSetting,
			})
			// LIFO dispose order: unregister endpoint first so no new calls arrive,
			// then stop and drain every running worker cleanly.
			sc.OnDispose(svc.StopAll)
			sc.Registry().RegisterInProcessEndpoint(sc, svc)
			return nil
		},
	}
}
