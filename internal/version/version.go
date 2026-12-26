package version

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// Version is the current Reims-Go release version. Release builds may override
// it at link time with:
//
//	-ldflags "-X github.com/Nwflower/reims-go/internal/version.Version=v0.3.1"
var Version = "v0.3.1"

const (
	DefaultReleasesRepo = "Nwflower/Reims-Go"
	DefaultAPIBase      = "https://api.github.com"
	DefaultWebBase      = "https://github.com"

	ChannelStable = "stable"
	ChannelAlpha  = "alpha"
	ChannelDev    = "dev"
)

// NormalizeChannel canonicalizes an app update channel string into
// "stable", "alpha", or "dev" (defaulting to "stable").
func NormalizeChannel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ChannelAlpha:
		return ChannelAlpha
	case ChannelDev:
		return ChannelDev
	default:
		return ChannelStable
	}
}

// KeepsPreviousInstall reports whether the selected app update channel must
// preserve the previous executable (.old) and downloaded installers on startup
// so users can roll back from prerelease builds.
func KeepsPreviousInstall(channel string) bool {
	ch := NormalizeChannel(channel)
	return ch == ChannelAlpha || ch == ChannelDev
}

var (
	reDevAssetVer = regexp.MustCompile(`(?i)^reims-go-(v\d+\.\d+\.\d+-dev-[0-9a-z.-]+)-(?:windows-amd64\.exe|(?:darwin|macos)-arm64\.(?:zip|dmg))$`)
	reDevTitleVer = regexp.MustCompile(`(?i)\b(v\d+\.\d+\.\d+-dev-[0-9a-z.-]+)\b`)
)

// Source configures where app releases are checked. REIMS_GO_RELEASES_REPO
// overrides the repository (for forks and testing).
type Source struct {
	target  string
	APIBase string
	WebBase string
	Repo    string
	Client  *http.Client
}

func DefaultSource() Source {
	repo := os.Getenv("REIMS_GO_RELEASES_REPO")
	if repo == "" {
		repo = DefaultReleasesRepo
	}
	return Source{
		APIBase: DefaultAPIBase,
		WebBase: DefaultWebBase,
		Repo:    repo,
		Client:  netproxy.NewClient(),
	}
}

// UpdateInfo describes the latest eligible Reims-Go application release.
type UpdateInfo struct {
	Current     string `json:"current"`
	Latest      string `json:"latest"`
	Channel     string `json:"channel,omitempty"`
	HasUpdate   bool   `json:"has_update"`
	PageURL     string `json:"page_url,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
	AssetName   string `json:"asset_name,omitempty"`
	AssetSize   int64  `json:"asset_size,omitempty"`
	// AssetSHA256 is the lowercase 64-hex SHA-256 parsed from GitHub's
	// assets[].digest field; an in-app update refuses to install without it.
	AssetSHA256 string `json:"asset_sha256,omitempty"`
	PublishedAt string `json:"published_at,omitempty"`
}

type (
	ghRelease = fetch.GitHubRelease
	ghAsset   = fetch.GitHubAsset
)

func parseSHA256Digest(raw string) string {
	return fetch.ParseSHA256Digest(raw)
}

func parseVersion(v string) (pluginproto.SemVer, bool) {
	s := strings.TrimSpace(v)
	core := strings.TrimPrefix(s, "v")
	if idx := strings.IndexByte(core, '+'); idx >= 0 {
		core = core[:idx]
	}
	if idx := strings.IndexByte(core, '-'); idx >= 0 {
		core = core[:idx]
	}
	// Require at least MAJOR.MINOR so bare integers like "1" or "v2" are not
	// treated as app releases.
	if !strings.Contains(core, ".") {
		return pluginproto.SemVer{}, false
	}
	sv, err := pluginproto.ParseSemVer(s)
	if err != nil {
		return pluginproto.SemVer{}, false
	}
	return sv, true
}

// Compare compares two semver strings: returns -1 if a < b, 0 if equal, +1 if a > b.
// Prerelease versions (e.g. v0.2.9-alpha.1, v0.2.9-dev-66da194) rank lower than
// the matching stable release (v0.2.9) per SemVer 2.0.0.
func Compare(a, b string) int {
	av, aOK := parseVersion(a)
	bv, bOK := parseVersion(b)
	if !aOK && !bOK {
		return 0
	}
	if !aOK {
		return -1
	}
	if !bOK {
		return 1
	}
	return av.Compare(bv)
}

type releaseCandidate struct {
	rel     *ghRelease
	ver     string
	channel string
	rolling bool
}

func (s Source) classifyRelease(r *ghRelease) (releaseCandidate, bool) {
	if r == nil || r.Draft {
		return releaseCandidate{}, false
	}
	if strings.EqualFold(r.TagName, "dev") {
		ver := ""
		for _, a := range r.Assets {
			if m := reDevAssetVer.FindStringSubmatch(a.Name); len(m) == 2 {
				if ver == "" {
					ver = m[1]
				}
				target := strings.Replace(strings.ToLower(a.Name), "-macos-arm64.", "-darwin-arm64.", 1)
				if strings.Contains(target, "-"+s.platformTarget()+".") {
					ver = m[1]
					break
				}
			}
		}
		if ver == "" {
			if m := reDevTitleVer.FindStringSubmatch(r.Name); len(m) == 2 {
				ver = m[1]
			}
		}
		if ver == "" {
			return releaseCandidate{}, false
		}
		if sv, ok := parseVersion(ver); !ok || sv.Pre == "" {
			return releaseCandidate{}, false
		}
		return releaseCandidate{rel: r, ver: ver, channel: ChannelDev, rolling: true}, true
	}
	if !strings.HasPrefix(r.TagName, "v") {
		return releaseCandidate{}, false
	}
	sv, ok := parseVersion(r.TagName)
	if !ok {
		return releaseCandidate{}, false
	}
	if !r.Prerelease && sv.Pre == "" {
		return releaseCandidate{rel: r, ver: r.TagName, channel: ChannelStable}, true
	}
	lowPre := strings.ToLower(sv.Pre)
	if strings.HasPrefix(lowPre, "alpha") {
		return releaseCandidate{rel: r, ver: r.TagName, channel: ChannelAlpha}, true
	}
	if strings.HasPrefix(lowPre, "dev") {
		return releaseCandidate{rel: r, ver: r.TagName, channel: ChannelDev}, true
	}
	return releaseCandidate{}, false
}

func channelAccepts(selected, releaseChannel string) bool {
	switch NormalizeChannel(selected) {
	case ChannelDev:
		return releaseChannel == ChannelStable || releaseChannel == ChannelAlpha || releaseChannel == ChannelDev
	case ChannelAlpha:
		return releaseChannel == ChannelStable || releaseChannel == ChannelAlpha
	default:
		return releaseChannel == ChannelStable
	}
}

func isSameBaseDevBuild(a, b string) bool {
	av, aOK := parseVersion(a)
	bv, bOK := parseVersion(b)
	if !aOK || !bOK {
		return false
	}
	return av.Major == bv.Major && av.Minor == bv.Minor && av.Patch == bv.Patch &&
		strings.HasPrefix(strings.ToLower(av.Pre), "dev-") &&
		strings.HasPrefix(strings.ToLower(bv.Pre), "dev-")
}

// CheckUpdate queries GitHub Releases for the newest eligible Reims-Go
// release on the requested channel ("stable", "alpha", or "dev").
func (s Source) CheckUpdate(ctx context.Context, current, channel string) (UpdateInfo, error) {
	if current == "" {
		current = Version
	}
	ch := NormalizeChannel(channel)
	info := UpdateInfo{Current: current, Channel: ch}
	client := s.Client
	if client == nil {
		client = netproxy.NewClient()
	}
	rels, err := fetch.FetchGitHubReleases(ctx, client, s.APIBase, s.Repo, 1)
	if err != nil {
		if errors.Is(err, fetch.ErrGitHubRateLimited) {
			return info, err
		}
		return info, fmt.Errorf("check app updates: %w", err)
	}

	var best *releaseCandidate
	for i := range rels {
		cand, ok := s.classifyRelease(&rels[i])
		if !ok || !channelAccepts(ch, cand.channel) {
			continue
		}
		if best == nil {
			c := cand
			best = &c
			continue
		}
		if isSameBaseDevBuild(cand.ver, best.ver) {
			// Prefer the rolling "dev" tag (or newer published_at) over hex hash order.
			if cand.rolling && !best.rolling {
				c := cand
				best = &c
			} else if cand.rolling == best.rolling && cand.rel.PublishedAt > best.rel.PublishedAt {
				c := cand
				best = &c
			}
			continue
		}
		if Compare(cand.ver, best.ver) > 0 {
			c := cand
			best = &c
		}
	}
	if best == nil {
		info.Latest = current
		return info, nil
	}

	info.Latest = best.ver
	info.Channel = best.channel
	info.PageURL = best.rel.HTMLURL
	if info.PageURL == "" && s.WebBase != "" {
		info.PageURL = fmt.Sprintf("%s/%s/releases/tag/%s", strings.TrimRight(s.WebBase, "/"), s.Repo, best.rel.TagName)
	}
	info.PublishedAt = best.rel.PublishedAt
	if info.PublishedAt == "" {
		info.PublishedAt = best.rel.CreatedAt
	}
	s.selectAsset(&info, *best)
	if best.rolling && isSameBaseDevBuild(current, best.ver) {
		// Rolling dev builds carry non-monotonic short commit SHAs; any different SHA on the
		// same base version is a newer rolling build.
		info.HasUpdate = !strings.EqualFold(strings.TrimSpace(current), strings.TrimSpace(best.ver))
	} else {
		info.HasUpdate = Compare(current, best.ver) < 0
	}
	return info, nil
}
