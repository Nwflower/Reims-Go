package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

func TestAppGitHubMirrorConfigAndUpgradeCompatibility(t *testing.T) {
	t.Cleanup(func() { netproxy.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{}) })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "reims-go.json")
	// Legacy config written by an earlier version without github_mirror_* fields.
	legacyJSON := `{
  "data_root": "` + filepath.ToSlash(dir) + `",
  "locale": "zh-CN",
  "auto_pin_pcores": true,
  "runtime_channel": "stable",
  "host_dns_mode": "doh",
  "host_dns_doh_url": "https://dns.alidns.com/dns-query"
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: loaded}
	a.syncGitHubMirrorLocked()

	const releaseURL = "https://github.com/reims-go/reims-vgpu/releases/download/runtime-abc/reims-runtime-win-x64-abc.tar.zst"

	// Upgrade must stay disabled and route directly to github.com.
	if got := a.GetGitHubMirrorConfig(); got.Enabled || got.URL != netproxy.DefaultGitHubMirrorURL {
		t.Fatalf("upgraded GetGitHubMirrorConfig() = %+v", got)
	}
	if active := netproxy.GetGitHubMirrorConfig(); active.Enabled {
		t.Fatalf("upgraded active netproxy mirror = %+v, want disabled", active)
	}
	if dest := netproxy.RewriteGitHubURL(releaseURL); dest != releaseURL {
		t.Fatalf("upgraded destination = %q, want direct %q", dest, releaseURL)
	}

	// Saving an unrelated preference must not enable the mirror.
	if err := a.SetAgentTakeoverPauseSec(15); err != nil {
		t.Fatal(err)
	}
	if active := netproxy.GetGitHubMirrorConfig(); active.Enabled {
		t.Fatalf("unrelated save enabled mirror: %+v", active)
	}

	// Reject invalid mirror configurations without mutating state.
	for _, bad := range []netproxy.GitHubMirrorConfig{
		{Enabled: true, URL: ""},
		{Enabled: true, URL: "http://gh-proxy.org"},
		{Enabled: true, URL: "https://github.com"},
		{Enabled: false, URL: "https://user:pass@gh-proxy.org"},
		{Enabled: true, URL: "https://gh-proxy.org?x=1"},
	} {
		if err := a.SetGitHubMirrorConfig(bad); err == nil {
			t.Fatalf("SetGitHubMirrorConfig accepted invalid %+v", bad)
		}
		if _, err := a.TestGitHubMirror(bad); err == nil {
			t.Fatalf("TestGitHubMirror accepted invalid %+v", bad)
		}
	}

	// Opting in normalizes, persists, and immediately activates URL rewriting.
	if err := a.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{
		Enabled: true,
		URL:     "  https://ghfast.top/https://github.com/  ",
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.GetGitHubMirrorConfig(); !got.Enabled || got.URL != "https://ghfast.top" {
		t.Fatalf("enabled GetGitHubMirrorConfig() = %+v", got)
	}
	if dest := netproxy.RewriteGitHubURL(releaseURL); dest != "https://ghfast.top/"+releaseURL {
		t.Fatalf("enabled destination = %q", dest)
	}

	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !persisted.GitHubMirrorEnabled || persisted.GitHubMirrorURL != "https://ghfast.top" {
		t.Fatalf("persisted mirror = (%v, %q)", persisted.GitHubMirrorEnabled, persisted.GitHubMirrorURL)
	}
	if persisted.HostDNSMode != "doh" || persisted.HostDNSDoHURL != "https://dns.alidns.com/dns-query" {
		t.Fatalf("unrelated HostDNS settings overwritten: %+v", persisted)
	}

	// Turning the switch off restores direct routing while preserving the chosen URL.
	if err := a.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{
		Enabled: false,
		URL:     "https://ghfast.top",
	}); err != nil {
		t.Fatal(err)
	}
	if dest := netproxy.RewriteGitHubURL(releaseURL); dest != releaseURL {
		t.Fatalf("disabled destination = %q, want direct %q", dest, releaseURL)
	}
	if got := a.GetGitHubMirrorConfig(); got.Enabled || got.URL != "https://ghfast.top" {
		t.Fatalf("disabled GetGitHubMirrorConfig() = %+v", got)
	}

	// Connection test honors app context cancellation.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.ctx = ctx
	if _, err := a.TestGitHubMirror(netproxy.GitHubMirrorConfig{URL: "https://gh-proxy.org"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("TestGitHubMirror canceled context = %v, want context.Canceled", err)
	}
}

func TestAppGitHubMirrorRejectsReadOnlyDataRoot(t *testing.T) {
	t.Cleanup(func() { netproxy.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{}) })

	a := &App{
		cfg:  &config.Config{DataRoot: t.TempDir()},
		root: dataroot.Status{ReadOnly: true, Reason: dataroot.ReasonNewer},
	}
	err := a.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{Enabled: true, URL: "https://gh-proxy.org"})
	if err == nil || !strings.Contains(err.Error(), "E_DATAROOT_NEWER") {
		t.Fatalf("expected read-only data root error, got %v", err)
	}
}
