package netproxy

import (
	"net/http"
	"net/url"
	"testing"
)

func TestParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		server string
		scheme string
		want   string
	}{
		{"127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"http://127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"socks5://127.0.0.1:7891", "https", "socks5://127.0.0.1:7891"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891", "https", "http://127.0.0.1:7891"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891", "http", "http://127.0.0.1:7890"},
		{"socks=127.0.0.1:10808", "https", "socks5://127.0.0.1:10808"},
		{"http=127.0.0.1:8080", "https", "http://127.0.0.1:8080"},
		{"", "https", ""},
	}
	for _, tc := range cases {
		u, err := parseWindowsProxyServer(tc.server, tc.scheme)
		if err != nil {
			t.Fatalf("parseWindowsProxyServer(%q, %q) err = %v", tc.server, tc.scheme, err)
		}
		got := ""
		if u != nil {
			got = u.String()
		}
		if got != tc.want {
			t.Errorf("parseWindowsProxyServer(%q, %q) = %q, want %q", tc.server, tc.scheme, got, tc.want)
		}
	}
}

func TestShouldBypassWindowsProxy(t *testing.T) {
	override := "localhost;127.*;10.*;*.local;<local>"
	for host, want := range map[string]bool{
		"localhost":      true,
		"127.0.0.1":      true,
		"10.0.0.5":       true,
		"nas.local":      true,
		"intranet":       true,
		"api.github.com": false,
		"github.com":     false,
	} {
		if got := shouldBypassWindowsProxy(override, host); got != want {
			t.Errorf("shouldBypassWindowsProxy(%q, %q) = %v, want %v", override, host, got, want)
		}
	}
}

func TestProxyFromEnvTakesPrecedence(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:19999")
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/Nwflower/reims-go/releases", nil)
	u, err := ProxyFromEnvOrSystem(req)
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || u.String() != "http://127.0.0.1:19999" {
		t.Fatalf("got %v, want http://127.0.0.1:19999", u)
	}
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		t.Setenv(k, "")
	}
}

func TestProxyFromEnvNoProxyOverridesSystemProxy(t *testing.T) {
	sysURL, err := url.Parse("http://127.0.0.1:7890")
	if err != nil {
		t.Fatal(err)
	}
	origSys := systemProxyFunc
	systemProxyFunc = func(*http.Request) (*url.URL, error) {
		return sysURL, nil
	}
	t.Cleanup(func() { systemProxyFunc = origSys })

	mustURL := func(raw string) *http.Request {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}

	t.Run("unset_env_falls_back_to_system_proxy", func(t *testing.T) {
		clearProxyEnv(t)
		u, err := ProxyFromEnvOrSystem(mustURL("https://api.github.com/releases"))
		if err != nil {
			t.Fatal(err)
		}
		if u == nil || u.String() != sysURL.String() {
			t.Fatalf("got %v, want %s", u, sysURL)
		}
	})

	t.Run("no_proxy_only_bypasses_system_proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("NO_PROXY", "api.github.com,.corp.local,10.0.0.0/8,localhost,127.0.0.1:8080")
		for _, directURL := range []string{
			"https://api.github.com/releases",
			"https://svc.corp.local/health",
			"https://10.1.2.3/internal",
			"http://localhost:8080/ping",
			"http://127.0.0.1:8080/ping",
		} {
			u, err := ProxyFromEnvOrSystem(mustURL(directURL))
			if err != nil {
				t.Fatalf("ProxyFromEnvOrSystem(%s) err = %v", directURL, err)
			}
			if u != nil {
				t.Fatalf("ProxyFromEnvOrSystem(%s) = %s, want direct (nil) due to NO_PROXY", directURL, u)
			}
		}
		u, err := ProxyFromEnvOrSystem(mustURL("https://example.org/file"))
		if err != nil {
			t.Fatal(err)
		}
		if u == nil || u.String() != sysURL.String() {
			t.Fatalf("unmatched host got %v, want system proxy %s", u, sysURL)
		}
	})

	t.Run("no_proxy_wildcard_bypasses_system_proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("NO_PROXY", "*")
		for _, raw := range []string{"https://example.org/file", "http://localhost:8080/ping"} {
			u, err := ProxyFromEnvOrSystem(mustURL(raw))
			if err != nil {
				t.Fatal(err)
			}
			if u != nil {
				t.Fatalf("NO_PROXY=* for %s got %s, want nil", raw, u)
			}
		}
	})

	t.Run("no_proxy_with_env_proxy_does_not_fall_back_to_system_proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:19999")
		t.Setenv("NO_PROXY", "api.github.com")

		u, err := ProxyFromEnvOrSystem(mustURL("https://api.github.com/releases"))
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			t.Fatalf("bypassed host got %s, want nil (not system proxy)", u)
		}

		u, err = ProxyFromEnvOrSystem(mustURL("https://example.org/file"))
		if err != nil {
			t.Fatal(err)
		}
		if u == nil || u.String() != "http://127.0.0.1:19999" {
			t.Fatalf("proxied host got %v, want env proxy http://127.0.0.1:19999", u)
		}
	})

	t.Run("env_proxy_loopback_bypass_not_overridden_by_system_proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:19999")

		u, err := ProxyFromEnvOrSystem(mustURL("https://127.0.0.1:8443/local"))
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			t.Fatalf("loopback under HTTPS_PROXY got %s, want nil", u)
		}

		// HTTP_PROXY is unset, so plain HTTP still falls back to system proxy.
		u, err = ProxyFromEnvOrSystem(mustURL("http://example.org/file"))
		if err != nil {
			t.Fatal(err)
		}
		if u == nil || u.String() != sysURL.String() {
			t.Fatalf("http without HTTP_PROXY got %v, want system proxy %s", u, sysURL)
		}
	})
}
