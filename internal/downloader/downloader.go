// Package downloader defines the pluggable download provider contract shared by
// the plugin kernel, builtin parallel downloader, L3 sidecar downloaders,
// installer downloads, and release asset fetches.
package downloader

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ProxyModeDirect bypasses all HTTP/HTTPS environment and OS proxy settings.
// ProxyModeAuto connects directly for Apple CDN hosts and uses env/OS proxy elsewhere.
// ProxyModeSystem always uses env/OS proxy settings.
const (
	ProxyModeDirect = "direct"
	ProxyModeAuto   = "auto"
	ProxyModeSystem = "system"
)

// Request describes a single file or file-region download handed to a Provider.
type Request struct {
	URL                 string            `json:"url"`
	DestPath            string            `json:"dest_path"`
	DestOffset          int64             `json:"dest_offset,omitempty"`
	ExpectedSize        int64             `json:"expected_size,omitempty"`
	IntegrityURL        string            `json:"integrity_url,omitempty"`
	IntegrityBytes      []byte            `json:"integrity_bytes,omitempty"`
	ExpectedSHA256      string            `json:"expected_sha256,omitempty"`
	Headers             map[string]string `json:"headers,omitempty"`
	Resume              bool              `json:"resume"`
	DirectHint          bool              `json:"direct_hint,omitempty"`
	SameOriginRedirects bool              `json:"same_origin_redirects,omitempty"`
	// RefreshHeaders optionally fetches fresh auth headers (such as a new Apple
	// osrecovery AssetToken cookie) when a range request returns HTTP 401/403.
	RefreshHeaders func(ctx context.Context) (map[string]string, error) `json:"-"`
}

// CheckSameOriginRedirect limits redirects for downloads carrying origin-bound
// credentials and preserves net/http's default redirect limit.
func CheckSameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	origin := via[0].URL
	if req.URL.Scheme != origin.Scheme || !strings.EqualFold(req.URL.Host, origin.Host) || req.URL.User != nil {
		return fmt.Errorf("download redirected outside its origin")
	}
	return nil
}

// Progress reports live download state back to the host UI/CLI.
type Progress struct {
	Done        int64   `json:"done"`
	Total       int64   `json:"total"`
	SpeedBPS    float64 `json:"speed_bps,omitempty"`
	Connections int     `json:"connections,omitempty"`
	Message     string  `json:"message,omitempty"`
}

// Provider executes file or region downloads without spawning external UI windows.
type Provider interface {
	ID() string
	Download(ctx context.Context, req Request, onProgress func(Progress)) error
}

// IsAppleCDNHost reports whether rawURL points at Apple's public software update
// CDN where direct connections are typically fastest and bypass proxy quotas.
func IsAppleCDNHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "swcdn.apple.com" ||
		strings.HasSuffix(h, ".cdn-apple.com") ||
		strings.HasSuffix(h, ".apple.com") ||
		strings.HasSuffix(h, ".mzstatic.com")
}
