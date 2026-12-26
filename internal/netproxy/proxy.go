package netproxy

import (
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"
)

var systemProxyFunc = systemProxy

// ProxyFromEnvOrSystem resolves a proxy for req, preferring standard
// HTTP_PROXY/HTTPS_PROXY/NO_PROXY environment variables and falling back to
// the host OS proxy settings (Windows Internet Settings registry).
// An explicit NO_PROXY match (or an environment proxy configured for the
// request scheme that chooses direct) is never overridden by the OS proxy.
func ProxyFromEnvOrSystem(req *http.Request) (*url.URL, error) {
	return resolveProxy(req, httpproxy.FromEnvironment(), systemProxyFunc)
}

func resolveProxy(req *http.Request, cfg *httpproxy.Config, sysProxy func(*http.Request) (*url.URL, error)) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	if cfg != nil {
		if u, err := cfg.ProxyFunc()(req.URL); u != nil || err != nil {
			return u, err
		}
		if noProxyMatchesURL(cfg.NoProxy, req.URL) {
			return nil, nil
		}
		if envProxyConfiguredForScheme(cfg, req.URL.Scheme) {
			return nil, nil
		}
	}
	if sysProxy == nil {
		return nil, nil
	}
	return sysProxy(req)
}

func envProxyConfiguredForScheme(cfg *httpproxy.Config, scheme string) bool {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https":
		return strings.TrimSpace(cfg.HTTPSProxy) != ""
	case "http":
		return strings.TrimSpace(cfg.HTTPProxy) != ""
	default:
		return false
	}
}

func noProxyMatchesURL(noProxy string, u *url.URL) bool {
	if strings.TrimSpace(noProxy) == "" || u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		case "socks5":
			port = "1080"
		}
	}
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return noProxyMatchesLoopback(noProxy, host, port, ip)
	}
	probeURL := *u
	if probeURL.Scheme != "http" && probeURL.Scheme != "https" {
		probeURL.Scheme = "http"
	}
	probe := &httpproxy.Config{
		HTTPProxy:  "http://proxy.invalid:1",
		HTTPSProxy: "http://proxy.invalid:1",
		NoProxy:    noProxy,
	}
	proxyURL, err := probe.ProxyFunc()(&probeURL)
	return err == nil && proxyURL == nil
}

func noProxyMatchesLoopback(noProxy, host, port string, ip net.IP) bool {
	for _, p := range strings.Split(noProxy, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if p == "*" {
			return true
		}
		if _, cidr, err := net.ParseCIDR(p); err == nil {
			if ip != nil && cidr.Contains(ip) {
				return true
			}
			continue
		}
		phost, pport, err := net.SplitHostPort(p)
		if err == nil {
			if phost == "" {
				continue
			}
			if phost[0] == '[' && phost[len(phost)-1] == ']' {
				phost = phost[1 : len(phost)-1]
			}
		} else {
			phost = p
		}
		if pport != "" && pport != port {
			continue
		}
		if pip := net.ParseIP(phost); pip != nil {
			if ip != nil && pip.Equal(ip) {
				return true
			}
			continue
		}
		if ip == nil {
			phost = strings.TrimPrefix(phost, "*.")
			if phost == host || (strings.HasPrefix(phost, ".") && strings.HasSuffix(host, phost)) {
				return true
			}
		}
	}
	return false
}

// NewTransport returns an http.Transport configured with env/OS proxy support
// and bounded connection/header timeouts (without limiting streaming body
// download duration).
func NewTransport() *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.Proxy = ProxyFromEnvOrSystem
	tr.DialContext = (&net.Dialer{
		Timeout:   20 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	tr.TLSHandshakeTimeout = 20 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	return tr
}

// NewClient returns an http.Client using NewTransport wrapped with optional
// GitHub mirror rewriting.
func NewClient() *http.Client {
	return &http.Client{Transport: WrapRoundTripper(NewTransport())}
}

// parseWindowsProxyServer parses Windows Internet Settings ProxyServer values:
// either a single proxy ("127.0.0.1:7890", "http://127.0.0.1:7890") or a
// semicolon-separated per-scheme map ("http=127.0.0.1:7890;https=127.0.0.1:7890;socks=127.0.0.1:7891").
func parseWindowsProxyServer(server, reqScheme string) (*url.URL, error) {
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, nil
	}
	reqScheme = strings.ToLower(strings.TrimSpace(reqScheme))
	if reqScheme == "" {
		reqScheme = "http"
	}

	var chosen, chosenKey string
	if !strings.Contains(server, "=") {
		chosen = server
	} else {
		byScheme := map[string]string{}
		for _, entry := range strings.Split(server, ";") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				byScheme[k] = v
			}
		}
		for _, key := range []string{reqScheme, "http", "https", "socks5", "socks"} {
			if v, ok := byScheme[key]; ok {
				chosen = v
				chosenKey = key
				break
			}
		}
	}
	if chosen == "" {
		return nil, nil
	}
	if !strings.Contains(chosen, "://") {
		if chosenKey == "socks" || chosenKey == "socks5" {
			chosen = "socks5://" + chosen
		} else {
			// In Windows Internet Settings, "https=host:port" denotes an HTTP
			// CONNECT proxy used for HTTPS requests, not a TLS proxy endpoint.
			chosen = "http://" + chosen
		}
	}
	u, err := url.Parse(chosen)
	if err != nil || u.Host == "" {
		return nil, nil
	}
	return u, nil
}

// shouldBypassWindowsProxy evaluates Windows ProxyOverride rules (semicolon or
// whitespace separated patterns, including "<local>" and "*" wildcards).
func shouldBypassWindowsProxy(override, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	fields := strings.FieldsFunc(override, func(r rune) bool {
		return r == ';' || r == ' ' || r == '\t' || r == ','
	})
	for _, pat := range fields {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		if pat == "<local>" {
			if !strings.Contains(host, ".") || host == "localhost" || host == "127.0.0.1" || host == "::1" {
				return true
			}
			continue
		}
		// Strip optional scheme or port in Windows bypass rules (e.g. "http://*.local").
		if _, after, ok := strings.Cut(pat, "://"); ok {
			pat = after
		}
		if h, _, err := net.SplitHostPort(pat); err == nil && h != "" {
			pat = h
		}
		if pat == host {
			return true
		}
		if strings.ContainsAny(pat, "*?") {
			if matched, err := path.Match(pat, host); err == nil && matched {
				return true
			}
		}
	}
	return false
}
