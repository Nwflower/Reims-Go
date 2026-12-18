package market

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// InstallFromMarket downloads, verifies SHA-256, static-scans, and
// transactionally installs pluginID from the market index.
func (c *MarketClient) InstallFromMarket(ctx context.Context, mgr *plugin.Manager, pluginID string, opts MarketInstallOptions) (*plugin.PluginInfo, error) {
	if mgr == nil {
		return nil, errors.New("plugin manager is nil")
	}
	pluginID = strings.TrimSpace(pluginID)
	if !plugin.IsValidReverseDomainID(pluginID) {
		return nil, fmt.Errorf("invalid plugin id %q", pluginID)
	}

	idx, source, stale, fetchErr := c.LoadIndex(ctx, opts.ForceRefresh)
	vouched := c.vouches(source, stale)
	if fetchErr != nil && source == "fallback" && len(idx.Plugins) == 0 {
		return nil, fmt.Errorf("failed to fetch plugin market index: %w", fetchErr)
	}

	// Enforce soft withdrawal: refuse new installs and point to replacement.
	for _, w := range idx.Withdrawn {
		if w.ID == pluginID {
			reason := w.Reason.Get("en-US")
			if reason == "" {
				reason = w.Reason.Get("zh-CN")
			}
			if w.InsteadID != "" {
				return nil, fmt.Errorf("plugin %q has been withdrawn (%s); use %q instead", pluginID, reason, w.InsteadID)
			}
			return nil, fmt.Errorf("plugin %q has been withdrawn (%s)", pluginID, reason)
		}
	}

	selected := selectChannelEntries(idx.Plugins, opts.IncludeAlpha || strings.TrimSpace(opts.Version) != "")
	entry, ok := selected[pluginID]
	if !ok {
		return nil, fmt.Errorf("plugin %q not found in market index", pluginID)
	}
	if reqVer := strings.TrimSpace(opts.Version); reqVer != "" && reqVer != entry.Version {
		matched := false
		for _, candidate := range idx.Plugins {
			if candidate.ID != pluginID {
				continue
			}
			if strings.TrimSpace(candidate.Version) == reqVer {
				entry = candidate
				matched = true
				break
			}
			for _, rel := range candidate.Releases {
				if strings.TrimSpace(rel.Version) == reqVer {
					entry = candidate
					entry.Version = rel.Version
					if rel.Channel != "" {
						entry.Channel = rel.Channel
					}
					entry.DownloadURL = rel.DownloadURL
					entry.SHA256 = rel.SHA256
					entry.SizeBytes = rel.SizeBytes
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("version %q of plugin %q not found in market index", reqVer, pluginID)
		}
	}

	// Pre-download compatibility gate (engines + platform).
	if compat, reason := CheckMarketCompatibility(entry, c.hostVersion); !compat {
		return nil, fmt.Errorf("plugin %s@%s is incompatible with this host: %s", entry.ID, entry.Version, reason)
	}

	// Validate version, archive size, SHA-256, and download URL before touching the network or disk.
	if entry.Version == "" || strings.TrimSpace(entry.Version) != entry.Version ||
		strings.ContainsAny(entry.Version, `/\`) || strings.Contains(entry.Version, "..") {
		return nil, fmt.Errorf("market entry %s has invalid version %q", entry.ID, entry.Version)
	}
	if _, err := plugin.ParseSemVer(entry.Version); err != nil {
		return nil, fmt.Errorf("market entry %s has invalid version %q: %w", entry.ID, entry.Version, err)
	}
	if entry.SizeBytes < 0 || entry.SizeBytes > plugin.MaxPluginArchiveBytes {
		return nil, fmt.Errorf("market entry %s@%s declares invalid archive size %d", entry.ID, entry.Version, entry.SizeBytes)
	}
	wantSum := strings.ToLower(strings.TrimSpace(entry.SHA256))
	if len(wantSum) != 64 {
		return nil, fmt.Errorf("market entry %s@%s is missing a valid 64-char SHA-256 checksum", entry.ID, entry.Version)
	}
	if _, err := hex.DecodeString(wantSum); err != nil {
		return nil, fmt.Errorf("market entry %s@%s has invalid SHA-256 checksum", entry.ID, entry.Version)
	}
	if err := c.validateDownloadURL(entry.DownloadURL); err != nil {
		return nil, fmt.Errorf("market entry %s@%s has unsafe download URL: %w", entry.ID, entry.Version, err)
	}

	if err := os.MkdirAll(c.layout.TmpDir(), 0o755); err != nil {
		return nil, err
	}
	archiveName := fmt.Sprintf("market-%s-%s.zip", entry.ID, entry.Version)
	archivePath, err := plugin.SafeJoin(c.layout.TmpDir(), archiveName)
	if err != nil {
		return nil, fmt.Errorf("invalid market archive path for %s@%s: %w", entry.ID, entry.Version, err)
	}
	defer func() {
		_ = os.Remove(archivePath)
		_ = os.Remove(archivePath + ".part")
	}()

	if opts.OnPhase != nil {
		opts.OnPhase(MarketPhaseDownload)
	}
	maxBytes := plugin.MaxPluginArchiveBytes
	if entry.SizeBytes > 0 && entry.SizeBytes < maxBytes {
		maxBytes = entry.SizeBytes
	}
	if _, err := fetch.ResumeDirect(ctx, c.downloadClient, entry.DownloadURL, archivePath, entry.SizeBytes, wantSum, opts.OnProgress, fetch.ResumeOptions{
		BypassDownloader: true,
		MaxBytes:         maxBytes,
		StallTimeout:     c.downloadStallTimeout,
	}); err != nil {
		return nil, err
	}
	if opts.OnPhase != nil {
		opts.OnPhase(MarketPhaseInstall)
	}

	return mgr.InstallArchiveWithSource(ctx, archivePath, plugin.SourceMarket, plugin.PackageInstallOptions{
		ExpectedID:      entry.ID,
		ExpectedVersion: entry.Version,
		HostVersion:     c.hostVersion,
		Keyring:         opts.Keyring,
		AllowUnsigned:   true,
		IndexTrust:      indexTrust(entry, vouched),
	})
}

// CheckMarketCompatibility verifies platform and engines constraints before downloading.
func CheckMarketCompatibility(entry MarketEntry, hostVersion string) (bool, string) {
	platforms := entry.Platforms
	relaxable := plugin.LinuxDeclarativeRelax(entry.Tier, entry.Permissions)
	if relaxable {
		platforms = plugin.LinuxRelaxedPlatforms(platforms)
	}
	compat, reason := plugin.CheckHostCompatibility(platforms, entry.Engines, hostVersion)
	if !compat && runtime.GOOS == "linux" && !relaxable && platformOnlyMismatch(entry.Platforms) {
		// Only tailor the message when engines/API constraints are satisfied and
		// the sole blocker is the windows-x64 platform tag.
		if enginesOK, _ := plugin.CheckHostCompatibility(nil, entry.Engines, hostVersion); enginesOK {
			reason = "该插件为 Windows 专用（包含仅能在 Windows 运行的原生组件），当前 Linux 版本无法使用"
		}
	}
	return compat, reason
}

// platformOnlyMismatch reports whether the entry carries a windows-x64 tag that
// excludes linux-x64. Used to tailor the Linux-only error message.
func platformOnlyMismatch(platforms []string) bool {
	for _, p := range platforms {
		switch strings.ToLower(p) {
		case "windows-x64", "windows/amd64":
			return true
		}
	}
	return false
}

// indexTrust is the trust an install inherits from a vouching index.
func indexTrust(entry MarketEntry, vouched bool) plugin.TrustLevel {
	if !vouched {
		return ""
	}
	if entry.Trust == plugin.TrustOfficial || entry.Trust == plugin.TrustVerified {
		return entry.Trust
	}
	return ""
}
