package netproxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeGitHubMirrorURL(t *testing.T) {
	valid := map[string]string{
		"https://gh-proxy.org":                            "https://gh-proxy.org",
		"  HTTPS://GH-PROXY.ORG/  ":                       "https://gh-proxy.org",
		"https://gh-proxy.org:443/":                       "https://gh-proxy.org",
		"https://gh-proxy.org/https://github.com":         "https://gh-proxy.org",
		"https://gh-proxy.org/https://github.com/":        "https://gh-proxy.org",
		"https://proxy.example.com/gh/https://github.com": "https://proxy.example.com/gh",
		"https://proxy.example.com:8443/gh/":              "https://proxy.example.com:8443/gh",
		"https://proxy.example.com/{url}":                 "https://proxy.example.com/{url}",
		"https://mirror.example.com/{path}":               "https://mirror.example.com/{path}",
		"https://mirror.example.com/gh/{path}/":           "https://mirror.example.com/gh/{path}",
	}
	for in, want := range valid {
		got, err := NormalizeGitHubMirrorURL(in)
		if err != nil {
			t.Errorf("NormalizeGitHubMirrorURL(%q) unexpected error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("NormalizeGitHubMirrorURL(%q) = %q, want %q", in, got, want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"http://gh-proxy.org",
		"ftp://gh-proxy.org",
		"https://",
		"https://user:pass@gh-proxy.org",
		"https://gh-proxy.org?foo=1",
		"https://gh-proxy.org#frag",
		"https://gh-proxy.org/a b",
		"https://gh-proxy.org/\nfoo",
		"https://github.com",
		"https://www.github.com",
		"https://api.github.com",
		"https://raw.githubusercontent.com",
		"https://{url}.example.com",
		"https://mirror.example.com/{unknown}",
		"https://mirror.example.com/{url}/{path}",
		"https://mirror.example.com/{url",
	}
	for _, in := range invalid {
		if got, err := NormalizeGitHubMirrorURL(in); err == nil {
			t.Errorf("NormalizeGitHubMirrorURL(%q) = %q, want error", in, got)
		}
	}
}

func TestRewriteGitHubURLWith(t *testing.T) {
	releaseURL := "https://github.com/reims-go/reims-vgpu/releases/download/runtime-abc1234/reims-runtime-win-x64-abc1234.tar.zst"
	archiveURL := "https://github.com/acidanthera/OcBinaryData/archive/32500d5e3313f11cad00351ba1c6f9a4aa6cb0f7.zip"
	rawGitHubURL := "https://github.com/Nwflower/Reims-Go/raw/main/README.md"
	rawContentURL := "https://raw.githubusercontent.com/reims-go/plugins/dist/index.json"
	apiURL := "https://api.github.com/repos/Nwflower/Reims-Go/releases?per_page=100"
	atomURL := "https://github.com/Nwflower/Reims-Go/releases.atom"
	expandedURL := "https://github.com/Nwflower/Reims-Go/releases/expanded_assets/v0.2.16"
	appleURL := "https://updates.cdn-apple.com/2026FallFCS/Restore.ipsw"
	plainHTTPURL := "http://github.com/Nwflower/Reims-Go/releases/download/v0.2.16/a.zip"
	userInfoURL := "https://user:pass@github.com/Nwflower/Reims-Go/releases/download/v0.2.16/a.zip"

	t.Run("disabled keeps all URLs direct", func(t *testing.T) {
		cfg := GitHubMirrorConfig{Enabled: false, URL: "https://gh-proxy.org"}
		for _, u := range []string{releaseURL, archiveURL, rawGitHubURL, rawContentURL} {
			if got := RewriteGitHubURLWith(cfg, u); got != u {
				t.Errorf("disabled rewrite(%q) = %q", u, got)
			}
		}
	})

	t.Run("prefix proxy rewrites GitHub file and raw URLs only", func(t *testing.T) {
		cfg := GitHubMirrorConfig{Enabled: true, URL: "https://gh-proxy.org/https://github.com/"}
		cases := []struct {
			in, want string
		}{
			{releaseURL, "https://gh-proxy.org/" + releaseURL},
			{archiveURL, "https://gh-proxy.org/" + archiveURL},
			{rawGitHubURL, "https://gh-proxy.org/" + rawGitHubURL},
			{rawContentURL, "https://gh-proxy.org/" + rawContentURL},
			{apiURL, apiURL},
			{atomURL, atomURL},
			{expandedURL, expandedURL},
			{appleURL, appleURL},
			{plainHTTPURL, plainHTTPURL},
			{userInfoURL, userInfoURL},
		}
		for _, tc := range cases {
			if got := RewriteGitHubURLWith(cfg, tc.in); got != tc.want {
				t.Errorf("prefix rewrite(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("url placeholder template", func(t *testing.T) {
		cfg := GitHubMirrorConfig{Enabled: true, URL: "https://proxy.example.com/v1/{url}"}
		if got := RewriteGitHubURLWith(cfg, releaseURL); got != "https://proxy.example.com/v1/"+releaseURL {
			t.Errorf("{url} rewrite = %q", got)
		}
		if got := RewriteGitHubURLWith(cfg, rawContentURL); got != "https://proxy.example.com/v1/"+rawContentURL {
			t.Errorf("{url} raw rewrite = %q", got)
		}
	})

	t.Run("path placeholder replaces github.com host directly", func(t *testing.T) {
		cfg := GitHubMirrorConfig{Enabled: true, URL: "https://mirror.example.com/{path}"}
		want := "https://mirror.example.com/reims-go/reims-vgpu/releases/download/runtime-abc1234/reims-runtime-win-x64-abc1234.tar.zst"
		if got := RewriteGitHubURLWith(cfg, releaseURL); got != want {
			t.Errorf("{path} rewrite = %q, want %q", got, want)
		}
		if got := RewriteGitHubURLWith(cfg, rawContentURL); got != rawContentURL {
			t.Errorf("{path} should not rewrite raw.githubusercontent.com, got %q", got)
		}
		if got := RewriteGitHubURLWith(cfg, appleURL); got != appleURL {
			t.Errorf("{path} should not rewrite non-GitHub URL, got %q", got)
		}
	})
}

type captureRoundTripper struct {
	lastReq *http.Request
	closed  bool
}

func (c *captureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.lastReq = req
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func (c *captureRoundTripper) CloseIdleConnections() {
	c.closed = true
}

func TestWrapRoundTripperRoutingAndSafety(t *testing.T) {
	t.Cleanup(func() { SetGitHubMirrorConfig(GitHubMirrorConfig{}) })

	capRT := &captureRoundTripper{}
	wrapped := WrapRoundTripper(capRT)
	// Wrapping twice must not double-wrap.
	if WrapRoundTripper(wrapped) != wrapped {
		t.Fatal("WrapRoundTripper should be idempotent")
	}

	const dlURL = "https://github.com/Nwflower/Reims-Go/releases/download/v0.2.16/reims-go-v0.2.16-windows-amd64.zip"

	// Default disabled state routes directly to github.com.
	SetGitHubMirrorConfig(GitHubMirrorConfig{})
	req, _ := http.NewRequest(http.MethodGet, dlURL, nil)
	if _, err := wrapped.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if capRT.lastReq.URL.String() != dlURL || capRT.lastReq.Host != "github.com" {
		t.Fatalf("disabled route = (%q, host=%q), want direct github.com", capRT.lastReq.URL.String(), capRT.lastReq.Host)
	}

	// Enabled state rewrites GET without mutating the caller's request.
	SetGitHubMirrorConfig(GitHubMirrorConfig{Enabled: true, URL: "https://ghfast.top"})
	origReq, _ := http.NewRequest(http.MethodGet, dlURL, nil)
	if _, err := wrapped.RoundTrip(origReq); err != nil {
		t.Fatal(err)
	}
	wantURL := "https://ghfast.top/" + dlURL
	if capRT.lastReq.URL.String() != wantURL {
		t.Fatalf("enabled route URL = %q, want %q", capRT.lastReq.URL.String(), wantURL)
	}
	if capRT.lastReq.Host != "ghfast.top" {
		t.Fatalf("enabled route Host = %q, want ghfast.top", capRT.lastReq.Host)
	}
	if capRT.lastReq.URL.RequestURI() != "/"+dlURL {
		t.Fatalf("enabled route RequestURI = %q, want %q", capRT.lastReq.URL.RequestURI(), "/"+dlURL)
	}
	if origReq.URL.String() != dlURL {
		t.Fatalf("caller request was mutated to %q", origReq.URL.String())
	}

	// Authenticated, Cookie-bearing, or non-GET/HEAD requests must never route to a mirror.
	for _, tc := range []struct {
		name   string
		method string
		header string
		value  string
	}{
		{"POST", http.MethodPost, "", ""},
		{"Authorization", http.MethodGet, "Authorization", "Bearer secret-token"},
		{"Cookie", http.MethodGet, "Cookie", "session=secret"},
	} {
		r, _ := http.NewRequest(tc.method, dlURL, nil)
		if tc.header != "" {
			r.Header.Set(tc.header, tc.value)
		}
		if _, err := wrapped.RoundTrip(r); err != nil {
			t.Fatal(err)
		}
		if capRT.lastReq.URL.String() != dlURL {
			t.Errorf("%s request routed to %q, must stay direct", tc.name, capRT.lastReq.URL.String())
		}
	}

	// CloseIdleConnections forwards to underlying transport.
	if ci, ok := wrapped.(closeIdler); !ok {
		t.Fatal("wrapped RoundTripper does not implement CloseIdleConnections")
	} else {
		ci.CloseIdleConnections()
		if !capRT.closed {
			t.Fatal("CloseIdleConnections did not forward to base transport")
		}
	}
}

func TestTestGitHubMirror(t *testing.T) {
	t.Run("HEAD 200 succeeds", func(t *testing.T) {
		var gotPath, gotMethod string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.RequestURI
			if r.Header.Get("User-Agent") != "reims-go" {
				t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		res, err := testGitHubMirrorWithClient(context.Background(), srv.Client(), GitHubMirrorConfig{URL: srv.URL}, defaultGitHubMirrorTestURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotMethod != http.MethodHead || gotPath != "/"+defaultGitHubMirrorTestURL {
			t.Fatalf("probe saw (%s %s), want HEAD /%s", gotMethod, gotPath, defaultGitHubMirrorTestURL)
		}
		if res.StatusCode != http.StatusOK || res.Host == "" || res.ElapsedMS < 0 {
			t.Fatalf("unexpected test result: %+v", res)
		}
	})

	t.Run("HEAD 405 falls back to ranged GET", func(t *testing.T) {
		var sawRange string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			sawRange = r.Header.Get("Range")
			w.WriteHeader(http.StatusPartialContent)
		}))
		defer srv.Close()

		res, err := testGitHubMirrorWithClient(context.Background(), srv.Client(), GitHubMirrorConfig{URL: srv.URL}, defaultGitHubMirrorTestURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sawRange != "bytes=0-0" || res.StatusCode != http.StatusPartialContent {
			t.Fatalf("range=%q status=%d", sawRange, res.StatusCode)
		}
	})

	t.Run("non-2xx fails cleanly", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()

		if _, err := testGitHubMirrorWithClient(context.Background(), srv.Client(), GitHubMirrorConfig{URL: srv.URL}, defaultGitHubMirrorTestURL); err == nil || !strings.Contains(err.Error(), "502") {
			t.Fatalf("expected HTTP 502 error, got %v", err)
		}
	})

	t.Run("honors canceled context and rejects invalid URL", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		if _, err := testGitHubMirrorWithClient(ctx, srv.Client(), GitHubMirrorConfig{URL: srv.URL}, defaultGitHubMirrorTestURL); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if _, err := testGitHubMirrorWithClient(context.Background(), srv.Client(), GitHubMirrorConfig{URL: "http://insecure.example.com"}, defaultGitHubMirrorTestURL); err == nil {
			t.Fatal("expected error for plain http mirror URL")
		}
	})
}
