package netproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultGitHubMirrorURL is the default preset selected in Settings when a
	// user opts in to GitHub China mirror acceleration without choosing another
	// endpoint first.
	DefaultGitHubMirrorURL = "https://gh-proxy.org"

	// defaultGitHubMirrorTestURL is a small public file used by the Settings
	// connectivity test to measure mirror reachability and latency.
	defaultGitHubMirrorTestURL = "https://github.com/Nwflower/Reims-Go/raw/main/README.md"

	githubMirrorTestTimeout = 10 * time.Second
)

// GitHubMirrorConfig configures optional China mirror acceleration for
// read-only GitHub asset/raw fetches. Enabled is false by default.
type GitHubMirrorConfig struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
}

// GitHubMirrorPresets lists the mirror endpoints a failed direct GitHub
// download falls back to, in order. The first entry is the preset the Settings
// page selects by default.
var GitHubMirrorPresets = []string{
	DefaultGitHubMirrorURL,
	"https://ghfast.top",
	"https://gh-proxy.com",
}

// FallbackGitHubURLs rewrites a GitHub file URL through the mirrors that should
// be tried after a direct download fails: the configured mirror first when one
// is set, then GitHubMirrorPresets. Downloads keep their own SHA-256
// verification, so a mirror only ever supplies bytes that must match the pinned
// digest. Non-GitHub or non-file URLs yield nil.
func FallbackGitHubURLs(rawURL string) []string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return nil
	}
	bases := make([]string, 0, len(GitHubMirrorPresets)+1)
	if active := strings.TrimSpace(GetGitHubMirrorConfig().URL); active != "" {
		bases = append(bases, active)
	}
	bases = append(bases, GitHubMirrorPresets...)

	seen := map[string]bool{raw: true}
	var out []string
	for _, base := range bases {
		cfg, err := GitHubMirrorConfig{Enabled: true, URL: base}.Normalize()
		if err != nil {
			continue
		}
		rewritten := RewriteGitHubURLWith(cfg, raw)
		if rewritten == raw || seen[rewritten] {
			continue
		}
		seen[rewritten] = true
		out = append(out, rewritten)
	}
	return out
}

// GitHubMirrorTestResult reports latency and status from TestGitHubMirror.
type GitHubMirrorTestResult struct {
	Host       string `json:"host"`
	StatusCode int    `json:"status_code"`
	ElapsedMS  int64  `json:"elapsed_ms"`
}

// WithDefaults returns a copy whose empty URL is populated with
// DefaultGitHubMirrorURL for UI presentation, without enabling acceleration.
func (c GitHubMirrorConfig) WithDefaults() GitHubMirrorConfig {
	c.URL = strings.TrimSpace(c.URL)
	if c.URL == "" {
		c.URL = DefaultGitHubMirrorURL
	} else if normalized, err := NormalizeGitHubMirrorURL(c.URL); err == nil {
		c.URL = normalized
	}
	return c
}

// Normalize validates and canonicalizes c. When Disabled and URL is empty,
// URL stays empty; otherwise URL must be a valid HTTPS mirror endpoint.
func (c GitHubMirrorConfig) Normalize() (GitHubMirrorConfig, error) {
	trimmed := strings.TrimSpace(c.URL)
	if trimmed == "" {
		if c.Enabled {
			return GitHubMirrorConfig{}, errors.New("GitHub mirror URL is required when enabled")
		}
		return GitHubMirrorConfig{Enabled: false, URL: ""}, nil
	}
	normalized, err := NormalizeGitHubMirrorURL(trimmed)
	if err != nil {
		return GitHubMirrorConfig{}, err
	}
	return GitHubMirrorConfig{Enabled: c.Enabled, URL: normalized}, nil
}

// Validate checks whether c is valid to persist or apply.
func (c GitHubMirrorConfig) Validate() error {
	_, err := c.Normalize()
	return err
}

// NormalizeGitHubMirrorURL validates and canonicalizes a GitHub mirror/proxy
// base URL. Supported forms:
//   - Prefix proxy: "https://gh-proxy.org" or "https://gh-proxy.org/https://github.com"
//   - Explicit full-URL template: "https://proxy.example.com/{url}"
//   - Explicit path-replacement template: "https://mirror.example.com/{path}"
func NormalizeGitHubMirrorURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("GitHub mirror URL must not be empty")
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return "", errors.New("GitHub mirror URL must not contain whitespace or control characters")
		}
	}
	// Reject unsupported template braces; allow at most one {url} or {path}.
	if strings.ContainsAny(trimmed, "{}") {
		urlCount := strings.Count(trimmed, "{url}")
		pathCount := strings.Count(trimmed, "{path}")
		if urlCount+pathCount != 1 ||
			strings.ContainsAny(strings.ReplaceAll(strings.ReplaceAll(trimmed, "{url}", ""), "{path}", ""), "{}") {
			return "", errors.New("GitHub mirror URL only supports a single {url} or {path} placeholder")
		}
	}

	probe := strings.ReplaceAll(strings.ReplaceAll(trimmed, "{url}", "PLACEHOLDER_URL"), "{path}", "PLACEHOLDER_PATH")
	u, err := url.Parse(probe)
	if err != nil {
		return "", errors.New("GitHub mirror URL must be a valid https:// URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("GitHub mirror URL must use https://")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", errors.New("GitHub mirror URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("GitHub mirror URL must not contain user info")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("GitHub mirror URL must not contain a query string or fragment")
	}
	if strings.Contains(u.Host, "PLACEHOLDER_") {
		return "", errors.New("GitHub mirror placeholder must appear in the path, not the host")
	}
	if isDirectGitHubHost(host) {
		return "", errors.New("GitHub mirror URL must point to a mirror host rather than GitHub itself")
	}

	u.Scheme = "https"
	if port := u.Port(); port != "" && port != "443" {
		if strings.Contains(host, ":") {
			u.Host = "[" + host + "]:" + port
		} else {
			u.Host = host + ":" + port
		}
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}

	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		lowerPath := strings.ToLower(cleanPath)
		for _, suffix := range []string{"/https://github.com", "/http://github.com", "/https:/github.com", "/http:/github.com"} {
			if strings.HasSuffix(lowerPath, suffix) {
				cleanPath = strings.TrimRight(cleanPath[:len(cleanPath)-len(suffix)], "/")
				break
			}
		}
	}
	u.Path = cleanPath
	u.RawPath = ""

	out := u.String()
	out = strings.ReplaceAll(out, "PLACEHOLDER_URL", "{url}")
	out = strings.ReplaceAll(out, "PLACEHOLDER_PATH", "{path}")
	return strings.TrimRight(out, "/"), nil
}

func isDirectGitHubHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "github.com", "www.github.com", "api.github.com", "raw.githubusercontent.com":
		return true
	default:
		return false
	}
}

var (
	githubMirrorMu  sync.RWMutex
	githubMirrorCfg GitHubMirrorConfig
)

// SetGitHubMirrorConfig updates the process-wide GitHub mirror setting used by
// WrapRoundTripper and RewriteGitHubURL. Invalid configurations safely disable
// rewriting so outbound requests remain direct.
func SetGitHubMirrorConfig(cfg GitHubMirrorConfig) {
	normalized, err := cfg.Normalize()
	if err != nil {
		normalized = GitHubMirrorConfig{}
	}
	githubMirrorMu.Lock()
	githubMirrorCfg = normalized
	githubMirrorMu.Unlock()
}

// GetGitHubMirrorConfig returns the active process-wide GitHub mirror setting.
func GetGitHubMirrorConfig() GitHubMirrorConfig {
	githubMirrorMu.RLock()
	cfg := githubMirrorCfg
	githubMirrorMu.RUnlock()
	return cfg
}

// RewriteGitHubURL rewrites rawURL through the active process-wide GitHub
// mirror when enabled, or returns rawURL unchanged.
func RewriteGitHubURL(rawURL string) string {
	return RewriteGitHubURLWith(GetGitHubMirrorConfig(), rawURL)
}

// RewriteGitHubURLWith rewrites an eligible HTTPS GitHub download/raw URL using
// cfg, returning rawURL unchanged when disabled, invalid, or ineligible.
//
// In prefix mode (default, e.g. https://gh-proxy.org) and {url} template mode:
//   - github.com asset/file paths (/owner/repo/releases/download/..., /archive/..., /raw/...)
//     and raw.githubusercontent.com URLs are prefixed with the mirror base.
//   - HTML/Atom/API pages (e.g. api.github.com, /releases/expanded_assets/) are
//     left untouched because standard gh-proxy gateways only proxy file paths.
//
// In {path} mode (e.g. https://mirror.example.com/{path}):
//   - github.com paths directly replace https://github.com/ with the mirror template.
func RewriteGitHubURLWith(cfg GitHubMirrorConfig, rawURL string) string {
	if !cfg.Enabled {
		return rawURL
	}
	normalized, err := cfg.Normalize()
	if err != nil || !normalized.Enabled || normalized.URL == "" {
		return rawURL
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return rawURL
	}
	if port := u.Port(); port != "" && port != "443" {
		return rawURL
	}
	host := strings.ToLower(u.Hostname())
	canonical := u.String()

	if strings.Contains(normalized.URL, "{path}") {
		if host != "github.com" {
			return rawURL
		}
		targetPath := strings.TrimPrefix(u.EscapedPath(), "/")
		if u.RawQuery != "" {
			targetPath += "?" + u.RawQuery
		}
		if u.Fragment != "" {
			targetPath += "#" + u.Fragment
		}
		return strings.Replace(normalized.URL, "{path}", targetPath, 1)
	}

	if !isMirrorableGitHubFileURL(host, u.Path) {
		return rawURL
	}
	if strings.Contains(normalized.URL, "{url}") {
		return strings.Replace(normalized.URL, "{url}", canonical, 1)
	}
	return normalized.URL + "/" + canonical
}

func isMirrorableGitHubFileURL(host, urlPath string) bool {
	switch host {
	case "raw.githubusercontent.com":
		return strings.HasPrefix(urlPath, "/") && len(urlPath) > 1
	case "github.com":
		// Match /<owner>/<repo>/(releases/download|archive|raw)/...
		trimmed := strings.TrimPrefix(urlPath, "/")
		parts := strings.SplitN(trimmed, "/", 5)
		if len(parts) < 4 || parts[0] == "" || parts[1] == "" {
			return false
		}
		switch parts[2] {
		case "archive", "raw":
			return parts[3] != ""
		case "releases":
			return len(parts) >= 5 && parts[3] == "download" && parts[4] != ""
		default:
			return false
		}
	default:
		return false
	}
}

type closeIdler interface {
	CloseIdleConnections()
}

type githubMirrorRoundTripper struct {
	base http.RoundTripper
}

// WrapRoundTripper wraps base so eligible read-only GitHub asset/raw requests
// transparently route through the active China mirror when enabled. Requests
// carrying Authorization or Cookie headers, or non-GET/HEAD methods, are never
// rewritten.
func WrapRoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if _, ok := base.(*githubMirrorRoundTripper); ok {
		return base
	}
	return &githubMirrorRoundTripper{base: base}
}

func (rt *githubMirrorRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return rt.base.RoundTrip(req)
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return rt.base.RoundTrip(req)
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		return rt.base.RoundTrip(req)
	}
	orig := req.URL.String()
	rewritten := RewriteGitHubURL(orig)
	if rewritten == orig {
		return rt.base.RoundTrip(req)
	}
	nextURL, err := url.Parse(rewritten)
	if err != nil {
		return rt.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.URL = nextURL
	clone.Host = nextURL.Host
	clone.RequestURI = ""
	clone.Header.Del("Authorization")
	clone.Header.Del("Cookie")
	return rt.base.RoundTrip(clone)
}

func (rt *githubMirrorRoundTripper) CloseIdleConnections() {
	if c, ok := rt.base.(closeIdler); ok {
		c.CloseIdleConnections()
	}
}

// TestGitHubMirror verifies reachability and latency of cfg.URL by fetching a
// small public GitHub file through it, without changing the active setting.
func TestGitHubMirror(ctx context.Context, cfg GitHubMirrorConfig) (GitHubMirrorTestResult, error) {
	client := &http.Client{
		Transport: NewTransport(),
		Timeout:   githubMirrorTestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("redirect to non-HTTPS URL is not allowed")
			}
			if req.URL.User != nil {
				return errors.New("redirect with user info is not allowed")
			}
			return nil
		},
	}
	defer client.CloseIdleConnections()
	return testGitHubMirrorWithClient(ctx, client, cfg, defaultGitHubMirrorTestURL)
}

func testGitHubMirrorWithClient(ctx context.Context, client *http.Client, cfg GitHubMirrorConfig, probeURL string) (GitHubMirrorTestResult, error) {
	candidate := GitHubMirrorConfig{Enabled: true, URL: cfg.URL}
	normalized, err := candidate.Normalize()
	if err != nil {
		return GitHubMirrorTestResult{}, err
	}
	target := RewriteGitHubURLWith(normalized, probeURL)
	if target == probeURL {
		return GitHubMirrorTestResult{}, errors.New("mirror URL did not rewrite GitHub test URL")
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return GitHubMirrorTestResult{}, err
	}
	host := parsed.Host

	start := time.Now()
	status, err := probeMirrorOnce(ctx, client, http.MethodHead, target, false)
	if err == nil && status == http.StatusMethodNotAllowed {
		status, err = probeMirrorOnce(ctx, client, http.MethodGet, target, true)
	}
	if err != nil {
		return GitHubMirrorTestResult{}, err
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return GitHubMirrorTestResult{}, fmt.Errorf("HTTP %d", status)
	}
	return GitHubMirrorTestResult{
		Host:       host,
		StatusCode: status,
		ElapsedMS:  time.Since(start).Milliseconds(),
	}, nil
}

func probeMirrorOnce(ctx context.Context, client *http.Client, method, target string, ranged bool) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "reims-go")
	if ranged {
		req.Header.Set("Range", "bytes=0-0")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}
