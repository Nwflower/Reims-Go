package coreipc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func startAssets(t *testing.T, handler http.HandlerFunc) AssetEndpoint {
	t.Helper()
	var server AssetProxyServer
	ep, err := server.Start(handler)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return ep
}

func TestAssetAuth(t *testing.T) {
	ep := startAssets(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(assetHeader) != "" {
			t.Error("asset handler received secret")
		}
		w.WriteHeader(204)
	})
	token := hex.EncodeToString(ep.Token[:])
	if strings.Contains(fmt.Sprint(ep), ep.Address) || strings.Contains(fmt.Sprint(ep), token) {
		t.Fatal("logging exposed connection details")
	}
	for _, tc := range []struct {
		method, host string
		tokens       []string
		status       int
	}{
		{"GET", ep.Address, nil, 403},
		{"GET", ep.Address, []string{strings.Repeat("0", 64)}, 403},
		{"HEAD", ep.Address, []string{token, token}, 403},
		{"GET", "localhost", []string{token}, 403},
		{"GET", "127.0.0.1:1", []string{token}, 403},
		{"POST", ep.Address, []string{token}, 405},
		{"DELETE", ep.Address, nil, 405},
		{"GET", ep.Address, []string{token}, 204},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, "http://"+ep.Address+"/plugin", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		for _, v := range tc.tokens {
			req.Header.Add(assetHeader, v)
		}
		res, err := assetTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("%s: got %d want %d", tc.method, res.StatusCode, tc.status)
		}
	}
}

func TestAssetStreaming(t *testing.T) {
	const size = 16 << 20
	const path = "/plugin/a%2Fb?token=browser-token"
	headers := map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Security-Policy": "default-src 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
		"Content-Length":          strconv.Itoa(size),
	}
	chunk := bytes.Repeat([]byte("abcdefgh"), 4096)
	release := make(chan struct{})
	ep := startAssets(t, func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != path || r.Header.Get(assetHeader) != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected forwarding")
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set(assetHeader, "private")
		w.WriteHeader(200)
		if r.Method == "HEAD" {
			return
		}
		for i := range size / len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if i == 0 {
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
		}
	})
	var proxy AssetProxyHandler
	if err := proxy.Update(ep); err != nil {
		t.Fatal(err)
	}
	ui := httptest.NewServer(&proxy)
	defer ui.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, method := range []string{"HEAD", "GET"} {
		req, err := http.NewRequestWithContext(ctx, method, ui.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(assetHeader, "spoofed")
		req.Header.Set("Cookie", "browser=private")
		res, err := ui.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 || res.Header.Get(assetHeader) != "" {
			t.Fatal("leaked internal header or wrong status")
		}
		for k, v := range headers {
			if res.Header.Get(k) != v {
				t.Fatalf("%s mismatch %q", k, res.Header.Get(k))
			}
		}
		if method == "HEAD" {
			if n, err := io.Copy(io.Discard, res.Body); n != 0 || err != nil {
				t.Fatal("HEAD body", n, err)
			}
			continue
		}
		// The first chunk must reach the browser while Core is still blocked.
		sum, want := sha256.New(), sha256.New()
		if _, err := io.CopyN(sum, res.Body, int64(len(chunk))); err != nil {
			t.Fatal(err)
		}
		close(release)
		n, err := io.Copy(sum, res.Body)
		for range size / len(chunk) {
			want.Write(chunk)
		}
		if err != nil || n+int64(len(chunk)) != size || !bytes.Equal(sum.Sum(nil), want.Sum(nil)) {
			t.Fatal("corrupt asset", n, err)
		}
	}
}

func TestAssetRotationAndErrors(t *testing.T) {
	var proxy AssetProxyHandler
	check := func(method string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		proxy.ServeHTTP(nonBlockingRecorder{w}, httptest.NewRequest(method, "http://browser.invalid/plugin", nil))
		if w.Code != status || w.Body.String() != want {
			t.Fatalf("status %d body %q", w.Code, w.Body.String())
		}
	}
	check("GET", 503, "")
	check("PATCH", 405, "")
	var first AssetProxyServer
	ep, err := first.Start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", 410) }))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err = proxy.Update(ep); err != nil {
		t.Fatal(err)
	}
	check("GET", 410, "gone\n")
	for _, addr := range []string{"example.org:80", "127.0.0.1:0", "127.0.0.1:80@external", "[::1]:80"} {
		if proxy.Update(AssetEndpoint{addr, ep.Token}) == nil {
			t.Fatal("accepted", addr)
		}
	}
	check("GET", 410, "gone\n")
	first.Close()
	check("GET", 502, "assets unavailable\n")
	next := startAssets(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://example.invalid")
		w.WriteHeader(302)
	})
	if next.Token == ep.Token {
		t.Fatal("reused token")
	}
	if err = proxy.Update(next); err != nil {
		t.Fatal(err)
	}
	check("GET", 302, "")
}
