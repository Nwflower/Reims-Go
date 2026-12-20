package builtin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// IDOpenCoreAssets is the built-in plugin that pre-fetches, imports and reports
// the pinned OpenCore packages reims-util needs while building a macOS VM's
// OpenCore image. Disabling it removes the pre-fetch and the settings entry.
const IDOpenCoreAssets = "builtin.opencore-assets"

// ServiceOpenCoreAssets is the registry service the plugin provides and the
// create flow looks up.
const ServiceOpenCoreAssets = "opencore.assets"

// OpenCoreAssetsSettingAutoPrepare toggles the pre-fetch on VM creation.
const OpenCoreAssetsSettingAutoPrepare = "auto_prepare"

// OpenCoreAssetsService caches and imports the pinned OpenCore packages.
// A disabled plugin provides no service, which leaves the create flow without a
// pre-fetch, mirror retry, or OpenCore settings entry.
type OpenCoreAssetsService interface {
	// Prepare ensures every pinned boot asset is cached. allowMirror is asked
	// before a failed GitHub download is retried through a mirror.
	Prepare(ctx context.Context, cfg config.Config, utilCommit, utilVersion string, allowMirror func(ctx context.Context, hosts string) bool, onUpdate func(installer.Update)) error
	// Import stores the package the user picked and reports its cache name.
	Import(cfg config.Config, path string) (string, error)
	// Missing names the pinned packages that are not cached yet.
	Missing(cfg config.Config) []string
}

// openCoreAssetsProvider implements OpenCoreAssetsService on top of the host
// callbacks, adding the plugin's own settings gate.
type openCoreAssetsProvider struct {
	cb HostCallbacks
}

func (p openCoreAssetsProvider) Prepare(ctx context.Context, cfg config.Config, utilCommit, utilVersion string, allowMirror func(ctx context.Context, hosts string) bool, onUpdate func(installer.Update)) error {
	if !p.autoPrepare() {
		return nil
	}
	return prepareOpenCoreAssets(ctx, cfg, utilCommit, utilVersion, allowMirror, onUpdate)
}

func (p openCoreAssetsProvider) Import(cfg config.Config, path string) (string, error) {
	return importOpenCoreAsset(cfg, path)
}

func (p openCoreAssetsProvider) Missing(cfg config.Config) []string {
	return missingOpenCoreAssets(cfg)
}

func (p openCoreAssetsProvider) autoPrepare() bool {
	if p.cb.GetSetting == nil {
		return true
	}
	if value, ok := p.cb.GetSetting(IDOpenCoreAssets, "", OpenCoreAssetsSettingAutoPrepare); ok {
		if enabled, ok := value.(bool); ok {
			return enabled
		}
	}
	return true
}

// prepareOpenCoreAssets caches every pinned boot asset reims-util needs during
// create. A runtime whose util version is unknown keeps the original behavior:
// it downloads the packages itself, because another commit pins different files
// and digests.
//
// When every source of a package fails, the failed packages are retried through
// GitHub mirrors after allowMirror approves them; every attempt still has to
// match its pinned SHA-256.
func prepareOpenCoreAssets(ctx context.Context, cfg config.Config, utilCommit, utilVersion string, allowMirror func(ctx context.Context, hosts string) bool, onUpdate func(installer.Update)) error {
	if !installer.ShouldPrefetchBootAssets(utilCommit, utilVersion) {
		return nil
	}
	var failed []installer.PinnedAsset
	var firstErrs []error
	for _, asset := range installer.PinnedBootAssets {
		err := installer.EnsureCachedAsset(ctx, cfg.XDGCacheDir(), asset, nil, onUpdate)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return err
		}
		failed = append(failed, asset)
		firstErrs = append(firstErrs, fmt.Errorf("%s: %w", asset.Name, err))
	}
	if len(failed) == 0 {
		return nil
	}
	firstErr := errors.Join(firstErrs...)

	hosts := make([]string, 0, len(failed))
	for _, asset := range failed {
		hosts = append(hosts, openCoreMirrorURLs(asset)...)
	}
	if len(hosts) == 0 || allowMirror == nil || !allowMirror(ctx, openCoreMirrorHosts(hosts)) {
		return firstErr
	}

	var retryErrs []error
	for _, asset := range failed {
		mirrors := openCoreMirrorURLs(asset)
		retryAsset := asset
		retryAsset.URL = ""
		retryAsset.URLs = mirrors
		if retryErr := installer.EnsureCachedAsset(ctx, cfg.XDGCacheDir(), retryAsset, nil, onUpdate); retryErr != nil {
			retryErrs = append(retryErrs, fmt.Errorf("%s: %w", asset.Name, retryErr))
		}
	}
	if len(retryErrs) > 0 {
		return fmt.Errorf("%w; mirror retry failed: %w", firstErr, errors.Join(retryErrs...))
	}
	return nil
}

// openCoreMirrorURLs returns the GitHub mirror rewrites of every direct source
// of asset that can be rewritten, deduplicated.
func openCoreMirrorURLs(asset installer.PinnedAsset) []string {
	direct := make([]string, 0, len(asset.URLs)+1)
	if u := strings.TrimSpace(asset.URL); u != "" {
		direct = append(direct, u)
	}
	for _, raw := range asset.URLs {
		if u := strings.TrimSpace(raw); u != "" {
			direct = append(direct, u)
		}
	}
	seen := make(map[string]bool, len(direct))
	for _, u := range direct {
		seen[u] = true
	}
	var out []string
	for _, u := range direct {
		for _, mirror := range netproxy.FallbackGitHubURLs(u) {
			if seen[mirror] {
				continue
			}
			seen[mirror] = true
			out = append(out, mirror)
		}
	}
	return out
}

// importOpenCoreAsset stores a package the user picked, matching it against the
// pinned digests, and reports which package it was.
func importOpenCoreAsset(cfg config.Config, path string) (string, error) {
	asset, err := installer.ImportPinnedAsset(cfg.XDGCacheDir(), path, installer.PinnedBootAssets)
	if err != nil {
		return "", err
	}
	return asset.Name, nil
}

// missingOpenCoreAssets names the pinned packages that are absent or do not
// match their pinned SHA-256 in the cache.
func missingOpenCoreAssets(cfg config.Config) []string {
	return installer.MissingCachedAssets(cfg.XDGCacheDir(), installer.PinnedBootAssets)
}

// openCoreMirrorHosts names the mirror hosts offered to the user, deduplicated.
func openCoreMirrorHosts(rawURLs []string) string {
	hosts := make([]string, 0, len(rawURLs))
	seen := map[string]bool{}
	for _, rawURL := range rawURLs {
		host := rawURL
		if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
			host = u.Host
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		hosts = append(hosts, host)
	}
	return strings.Join(hosts, ", ")
}

func defOpenCoreAssets(ver string, cb HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      IDOpenCoreAssets,
			Version: ver,
			Name:    plugin.LocalizedText{ZhCN: "OpenCore 资源准备", EnUS: "OpenCore Assets"},
			Description: plugin.LocalizedText{
				ZhCN: "创建 macOS 虚拟机前缓存 reims-util 需要的 OpenCore 发布包、OcBinaryData 与 OVMF，GitHub 不可用时改用镜像站或导入本地资源包，并按 SHA-256 校验",
				EnUS: "Caches the OpenCore release, OcBinaryData and OVMF that reims-util needs before a macOS VM is created, retrying through a mirror or a locally imported package when GitHub is unreachable, always verified by SHA-256",
			},
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Icon:           iconOpenCoreAssets,
			DefaultEnabled: true,
			Settings: &plugin.SettingsSchema{
				Title: plugin.LocalizedText{ZhCN: "OpenCore 资源准备", EnUS: "OpenCore Assets"},
				Scope: "app",
				Order: []string{OpenCoreAssetsSettingAutoPrepare},
				Properties: map[string]plugin.SettingProperty{
					OpenCoreAssetsSettingAutoPrepare: {
						Type:  "boolean",
						Title: plugin.LocalizedText{ZhCN: "创建虚拟机前自动准备资源包", EnUS: "Prepare the packages before creating a VM"},
						Description: plugin.LocalizedText{
							ZhCN: "关闭后不在创建前下载或准备 OpenCore 资源，改由 reims-util 在创建时自行下载",
							EnUS: "When off, the create flow prepares nothing and reims-util downloads the packages itself",
						},
						Default: true,
						Effect:  "immediate",
						Scope:   "app",
					},
				},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: desiredFn(IDOpenCoreAssets, true),
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Provide(ServiceOpenCoreAssets, "1.0.0", openCoreAssetsProvider{cb: cb})
			sc.Registry().RegisterDiagnostics(sc, plugin.DiagnosticsContribution{
				ID:    "opencore-assets-cache",
				Title: plugin.LocalizedText{ZhCN: "OpenCore 资源缓存", EnUS: "OpenCore Assets Cache"},
			}, func(_ context.Context, _ string) (plugin.DiagnosticsEntry, error) {
				data := map[string]any{"ready": true}
				if cb.GetConfig == nil {
					return plugin.DiagnosticsEntry{PluginID: IDOpenCoreAssets, Title: "OpenCore Assets Cache", Data: data}, nil
				}
				missing := missingOpenCoreAssets(cb.GetConfig())
				if len(missing) > 0 {
					data = map[string]any{"ready": false, "missing": missing}
				}
				return plugin.DiagnosticsEntry{
					PluginID: IDOpenCoreAssets,
					Title:    "OpenCore Assets Cache",
					Data:     data,
				}, nil
			})
			return nil
		},
	}
}
