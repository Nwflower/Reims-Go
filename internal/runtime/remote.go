package runtime

// Online install reads runtime packages tagged "runtime-<commit>" from
// GitHub Releases (archive, matching source archive, and
// SHA256SUMS.txt). GitHub prereleases map to the alpha channel; full releases
// map to the stable channel.

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	DefaultReleasesRepo  = "reims-go/reims-vgpu"
	FyRunReleasesRepo    = "Nwflower/Fyrun"
	fallbackReleasesRepo = "Nwflower/Reims-Go"
	DefaultAPIBase       = "https://api.github.com"
	DefaultWebBase       = "https://github.com"
	runtimeTagPrefix     = "runtime-"
	sumsAsset            = fetch.SumsAsset
)

var errRateLimited = fetch.ErrGitHubRateLimited
var errUnverifiedChannel = errors.New("cannot verify runtime release channel")

const (
	ChannelStable = "stable"
	ChannelAlpha  = "alpha"
	// channelLegacyCandidate is the legacy alias for alpha stored in older configs and manifests.
	channelLegacyCandidate = "candidate"
)

// NormalizeChannel maps a stored or user-given channel name to ChannelStable
// or ChannelAlpha ("candidate" maps to alpha; empty or unknown maps to stable).
func NormalizeChannel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case ChannelAlpha, channelLegacyCandidate:
		return ChannelAlpha
	}
	return ChannelStable
}

// maxReleasePages bounds how far ListRemote follows GitHub's pagination: the
// releases API returns at most 100 per page, and the repository also holds
// app releases and (until pruned) daily alpha runtimes.
const maxReleasePages = 10

// Source is where runtime releases are listed. REIMS_GO_RUNTIME_RELEASES_REPO
// overrides the repository (for forks and testing). Set Kind to FyRunKind
// on DefaultSource() to list FyRun instead of the legacy vGPU packages.
type Source struct {
	Kind    string
	APIBase string
	WebBase string
	Repo    string
	Client  *http.Client
}

// DefaultSource returns the default GitHub runtime source.
func DefaultSource() Source {
	repo := os.Getenv("REIMS_GO_RUNTIME_RELEASES_REPO")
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

// Remote is a runtime package published as a release.
type Remote struct {
	Kind        string `json:"kind,omitempty"`
	Commit      string `json:"commit"`
	Tag         string `json:"tag"`
	Channel     string `json:"channel"`
	PublishedAt string `json:"published_at"`
	PageURL     string `json:"page_url"`
	ArchiveName string `json:"archive_name"`
	ArchiveURL  string `json:"archive_url"`
	ArchiveSize int64  `json:"archive_size"`
	SumsURL     string `json:"sums_url"`
	SourceName  string `json:"source_name,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
}

type (
	ghRelease = fetch.GitHubRelease
	ghAsset   = fetch.GitHubAsset
)

// isAlphaRelease treats either an explicit prerelease flag or an "(alpha)" /
// "(candidate)" marker in the release title as alpha.
func isAlphaRelease(prerelease bool, name string) bool {
	if prerelease {
		return true
	}
	lower := strings.ToLower(name)
	return strings.Contains(lower, "(alpha)") || strings.Contains(lower, "(candidate)")
}

func (s Source) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return netproxy.NewClient()
}

func newRequest(ctx context.Context, url string) (*http.Request, error) {
	return fetch.NewRequest(ctx, url)
}

func (s Source) webBase() string {
	if s.WebBase != "" {
		return strings.TrimRight(s.WebBase, "/")
	}
	if strings.TrimRight(s.APIBase, "/") == DefaultAPIBase {
		return DefaultWebBase
	}
	return ""
}

// ListRemote lists published runtime packages, newest first. Alpha runtimes
// are included only when includeAlpha is set. If the default repository cannot
// be listed or yields no usable releases for the requested channel, it tries
// the fallback Reims-Go releases repository.
func (s Source) ListRemote(ctx context.Context, includeAlpha bool) ([]Remote, error) {
	// Never let a newer FyRun release take over the default driver's "latest".
	if s.Kind == "" && strings.EqualFold(s.Repo, FyRunReleasesRepo) {
		s.Kind = FyRunKind
	}
	if s.Kind == FyRunKind {
		if s.Repo == "" || strings.EqualFold(s.Repo, DefaultReleasesRepo) {
			s.Repo = FyRunReleasesRepo
		}
		list, err := s.listRemote(ctx, includeAlpha)
		if err == nil && len(list) == 0 && !includeAlpha {
			// VMs cannot run without FyRun, so until a stable runtime is
			// published the stable channel offers the prereleases.
			return s.listRemote(ctx, true)
		}
		return list, err
	}
	if s.Kind != "" && s.Kind != DefaultKind {
		return nil, fmt.Errorf("no release source for runtime kind %q", s.Kind)
	}
	list, err := s.listRemote(ctx, includeAlpha)
	if (err == nil && len(list) > 0) || !strings.EqualFold(s.Repo, DefaultReleasesRepo) || ctx.Err() != nil {
		return list, err
	}

	fallback := s
	fallback.Repo = fallbackReleasesRepo
	fbList, fallbackErr := fallback.listRemote(ctx, includeAlpha)
	// An empty result from either repository cannot resolve an unknown channel in the other.
	if len(fbList) == 0 && (errors.Is(err, errUnverifiedChannel) || errors.Is(fallbackErr, errUnverifiedChannel)) {
		return nil, errors.Join(err, fallbackErr)
	}
	if fallbackErr != nil {
		if err == nil {
			return list, nil
		}
		return nil, fmt.Errorf("%s: %w; %s: %w", s.Repo, err, fallback.Repo, fallbackErr)
	}
	if len(fbList) > 0 || err != nil {
		return fbList, nil
	}
	return list, nil
}

func (s Source) listRemote(ctx context.Context, includeAlpha bool) ([]Remote, error) {
	rels, err := fetch.FetchGitHubReleases(ctx, s.client(), s.APIBase, s.Repo, maxReleasePages)
	if err != nil {
		if errors.Is(err, errRateLimited) && s.webBase() != "" {
			fb, ferr := s.listRemoteWeb(ctx, includeAlpha)
			if ferr != nil {
				return nil, fmt.Errorf("%w; web fallback: %w", err, ferr)
			}
			return fb, nil
		}
		if errors.Is(err, errRateLimited) {
			return nil, err
		}
		return nil, fmt.Errorf("list runtime releases: %w", err)
	}
	var out []Remote
	sawHostArchive := false
	for _, r := range rels {
		commit := s.releaseCommit(r.TagName)
		if r.Draft || commit == "" {
			continue
		}
		pub := r.PublishedAt
		if pub == "" {
			pub = r.CreatedAt
		}
		pageURL := r.HTMLURL
		if pageURL == "" && s.webBase() != "" {
			pageURL = fmt.Sprintf("%s/%s/releases/tag/%s", s.webBase(), s.Repo, r.TagName)
		}
		rem := Remote{
			Kind:        s.Kind,
			Commit:      commit,
			Tag:         r.TagName,
			PublishedAt: pub,
			PageURL:     pageURL,
			Channel:     ChannelStable,
		}
		if isAlphaRelease(r.Prerelease, r.Name) {
			rem.Channel = ChannelAlpha
		}
		for _, a := range r.Assets {
			if rem.applyAsset(a.Name, a.URL, a.Size) {
				sawHostArchive = true
			}
		}
		if includeRemote(rem, includeAlpha) {
			out = append(out, rem)
		}
	}
	return finalizeRemoteList(out, sawHostArchive)
}

func (s Source) releaseCommit(tag string) string {
	if s.Kind == FyRunKind {
		tag = strings.TrimPrefix(tag, "fyrun-")
	}
	if commit, ok := strings.CutPrefix(tag, runtimeTagPrefix); ok && isSafeRuntimeSegment(commit) {
		return commit
	}
	return ""
}

func (rem *Remote) applyAsset(name, url string, size int64) bool {
	if name == sumsAsset {
		rem.SumsURL = url
		return false
	}
	if rem.Kind == FyRunKind {
		switch {
		case name == "fyrun-src-"+rem.Commit+".tar.gz":
			rem.SourceName, rem.SourceURL = name, url
		case isFyRunArchive(name, rem.Commit):
			// Prefer the packager's default ZIP regardless of asset order.
			if rem.ArchiveURL == "" || strings.HasSuffix(name, ".zip") {
				rem.ArchiveName, rem.ArchiveURL, rem.ArchiveSize = name, url, size
			}
			return true
		}
		return false
	}
	switch {
	case name == HostRuntimeArchiveName(rem.Commit):
		rem.ArchiveName, rem.ArchiveURL, rem.ArchiveSize = name, url, size
		return true
	case strings.HasPrefix(name, "reims-runtime-src-"):
		rem.SourceName, rem.SourceURL = name, url
	}
	return false
}

func includeRemote(rem Remote, includeAlpha bool) bool {
	// A release without its sums or sources is incomplete: never offer it.
	if rem.ArchiveURL == "" || rem.SumsURL == "" || rem.SourceURL == "" {
		return false
	}
	return includeAlpha || rem.Channel != ChannelAlpha
}

func finalizeRemoteList(out []Remote, sawHostArchive bool) ([]Remote, error) {
	if err := unpublishedLinuxRuntime(sawHostArchive); err != nil {
		return nil, err
	}
	sortRemotesNewestFirst(out)
	return out, nil
}

func sortRemotesNewestFirst(out []Remote) {
	sort.SliceStable(out, func(i, j int) bool {
		ti, ei := time.Parse(time.RFC3339, out[i].PublishedAt)
		tj, ej := time.Parse(time.RFC3339, out[j].PublishedAt)
		if ei == nil && ej == nil && !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].PublishedAt > out[j].PublishedAt
	})
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

var (
	reExpandedAssetHref = regexp.MustCompile(`href="(/[^"]+/releases/download/[^"]+)"`)
	rePrereleaseBadge   = regexp.MustCompile(`(?i)>\s*Pre-release\s*<`)
)

// listRemoteWeb reads runtime releases from GitHub's public Atom feed and
// expanded_assets fragments, which do not consume api.github.com's 60 req/hr
// unauthenticated IP quota.
func (s Source) listRemoteWeb(ctx context.Context, includeAlpha bool) ([]Remote, error) {
	web := s.webBase()
	atomURL := fmt.Sprintf("%s/%s/releases.atom", web, s.Repo)
	body, err := s.fetchText(ctx, atomURL, "application/atom+xml, application/xml")
	if err != nil {
		return nil, err
	}
	var feed atomFeed
	if err := xml.Unmarshal([]byte(body), &feed); err != nil {
		return nil, fmt.Errorf("parse releases.atom: %w", err)
	}
	var out []Remote
	var channelErr error
	sawHostArchive := false
	for _, e := range feed.Entries {
		var pageURL string
		for _, l := range e.Links {
			if l.Rel == "" || l.Rel == "alternate" {
				pageURL = l.Href
				break
			}
		}
		idx := strings.LastIndex(pageURL, "/releases/tag/")
		if idx < 0 {
			continue
		}
		tag := pageURL[idx+len("/releases/tag/"):]
		commit := s.releaseCommit(tag)
		if commit == "" {
			continue
		}
		channel := ChannelAlpha
		if !isAlphaRelease(false, e.Title) {
			tagURL := fmt.Sprintf("%s/%s/releases/tag/%s", web, s.Repo, tag)
			tagHTML, err := s.fetchText(ctx, tagURL, "text/html")
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if !includeAlpha {
					channelErr = fmt.Errorf("%w for %s: %w", errUnverifiedChannel, tag, err)
					log.Printf("[runtime] %v", channelErr)
					continue
				}
			} else if !rePrereleaseBadge.MatchString(tagHTML) {
				channel = ChannelStable
			}
		}
		expURL := fmt.Sprintf("%s/%s/releases/expanded_assets/%s", web, s.Repo, tag)
		expHTML, err := s.fetchText(ctx, expURL, "text/html")
		if err != nil {
			continue
		}
		rem := Remote{
			Kind:        s.Kind,
			Commit:      commit,
			Tag:         tag,
			Channel:     channel,
			PublishedAt: e.Updated,
			PageURL:     pageURL,
		}
		for _, m := range reExpandedAssetHref.FindAllStringSubmatch(expHTML, -1) {
			href := m[1]
			if rem.applyAsset(path.Base(href), web+href, 0) {
				sawHostArchive = true
			}
		}
		if includeRemote(rem, includeAlpha) {
			out = append(out, rem)
		}
	}
	if len(out) == 0 && channelErr != nil {
		return nil, channelErr
	}
	return finalizeRemoteList(out, sawHostArchive)
}

func (s Source) fetchText(ctx context.Context, rawURL, accept string) (string, error) {
	req, err := newRequest(ctx, rawURL)
	if err != nil {
		return "", err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch %s: HTTP %d", rawURL, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Pick finds a release by exact ID, revision-matching commit prefix, or the
// newest for "" / "latest".
func Pick(list []Remote, want string) (*Remote, error) {
	want = strings.TrimSpace(want)
	if len(list) == 0 {
		return nil, errors.New("no runtime release is published for this channel")
	}
	if want == "" || strings.EqualFold(want, "latest") {
		return &list[0], nil
	}
	for i := range list {
		if list[i].Commit == want {
			return &list[i], nil
		}
	}
	for i := range list {
		if sameRuntimeID(list[i].Commit, want) {
			return &list[i], nil
		}
	}
	for i := range list {
		if strings.HasPrefix(list[i].Commit, want) {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("no runtime release for %q", want)
}

// Progress reports bytes of the archive download.
type Progress = fetch.Progress

// Download fetches r's archive into dir, continuing a partial download, and
// checks it against the release's SHA256SUMS.txt. It returns the archive path.
func (s Source) Download(ctx context.Context, r Remote, dir string, onProgress Progress) (string, error) {
	if r.Kind == FyRunKind || s.Kind == FyRunKind || strings.EqualFold(s.Repo, FyRunReleasesRepo) {
		if !isFyRunArchive(r.ArchiveName, r.Commit) || r.SourceName != "fyrun-src-"+r.Commit+".tar.gz" {
			return "", fmt.Errorf("invalid FyRun release assets for %q", r.Commit)
		}
	}
	want, err := fetch.ExpectedSum(ctx, s.client(), r.SumsURL, r.ArchiveName)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return fetch.Resume(ctx, s.client(), r.ArchiveURL, filepath.Join(dir, r.ArchiveName), r.ArchiveSize, want, onProgress)
}

// DownloadsDir is where runtime archives are downloaded before install.
func DownloadsDir(cfg *config.Config) string {
	return filepath.Join(cfg.DataRoot, "downloads")
}

// splitRuntimeID separates "<commit>" and an optional patch-revision suffix
// such as "-p2" in "3731afd-p2".
func splitRuntimeID(id string) (base, rev string) {
	if i := strings.IndexByte(id, '-'); i >= 0 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

var suspendReleaseIDPattern = regexp.MustCompile(`^[0-9a-f]{7,40}(-p[1-9][0-9]*)?$`)

// SuspendCompatibilityID accepts a declaration only for its own release family.
// An absent declaration keeps the legacy exact-runtime checks.
func SuspendCompatibilityID(releaseID, declared string) string {
	releaseID = strings.ToLower(strings.TrimSpace(releaseID))
	declared = strings.ToLower(strings.TrimSpace(declared))
	base, _ := splitRuntimeID(releaseID)
	if !suspendReleaseIDPattern.MatchString(releaseID) || declared != base {
		return ""
	}
	return declared
}

// sameRuntimeID reports whether a and b refer to the same runtime build,
// allowing short/full commit prefix matching only within the same revision.
func sameRuntimeID(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	baseA, revA := splitRuntimeID(a)
	baseB, revB := splitRuntimeID(b)
	if revA != revB {
		return false
	}
	return strings.HasPrefix(baseA, baseB) || strings.HasPrefix(baseB, baseA)
}

// IsInstalled reports whether commit is already unpacked under runtimes/.
func IsInstalled(cfg *config.Config, commit string) bool {
	list, err := List(cfg)
	if err != nil {
		return false
	}
	for _, it := range list {
		if sameRuntimeID(it.Commit, commit) {
			return true
		}
	}
	return false
}
