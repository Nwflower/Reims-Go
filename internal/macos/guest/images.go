package guest

import "github.com/Nwflower/reims-go/internal/plugin"

// IDImages is the built-in optional plugin that provides the macOS image
// catalog and local image management tab inside the Images page.
const IDImages = "builtin.images.macos"

// NativeImageSourceMacOS identifies the host-mounted native macOS image view.
const NativeImageSourceMacOS = "macos"

// ImagesDefinition describes the built-in macOS image source plugin.
func ImagesDefinition(ver string, desired bool) plugin.PluginDef {
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      IDImages,
			Version: ver,
			Name:    plugin.LocalizedText{ZhCN: "macOS 镜像源", EnUS: "macOS Images"},
			Description: plugin.LocalizedText{
				ZhCN: "提供 Apple 官方 macOS 镜像目录浏览、下载与本地管理",
				EnUS: "Browse, download, and manage official macOS images from Apple",
			},
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Permissions:    []string{"ui:slot"},
			DefaultEnabled: true,
			Contributes: plugin.Contributes{
				ImageSources: []plugin.ImageSourceContribution{{
					ID:    NativeImageSourceMacOS,
					Title: plugin.LocalizedText{ZhCN: "macOS", EnUS: "macOS"},
					Description: plugin.LocalizedText{
						ZhCN: "Apple 提供的官方 macOS 镜像",
						EnUS: "Official macOS images from Apple",
					},
					Order:  0,
					Native: NativeImageSourceMacOS,
				}},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: desired,
	}
}
