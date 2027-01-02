package corehost

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uishell"
)

// As in the Wails contentTypeSniffer, only the three base methods survive.
type contentTypeSniffer struct{ http.ResponseWriter }

func TestPluginAssets(t *testing.T) {
	const limit = 16 << 20
	const csp = "default-src 'none'"
	f := setup(t)
	f.connect(t, &f.testApp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Reims-Asset-Internal-Token") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credentials leaked")
		}
		if r.URL.Query().Get("token") != "browser" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Security-Policy", csp)
		size := 10
		switch r.URL.Path {
		case "/truncated", "/chunked":
			if r.URL.Path == "/truncated" {
				w.Header().Set("Content-Length", "100")
			}
			_, _ = w.Write([]byte("partial-secret"))
			w.(http.Flusher).Flush()
			if r.URL.Path == "/chunked" {
				_, _ = w.Write(make([]byte, limit))
			}
			return
		case "/max":
			size = limit
		case "/large":
			size = limit + 1
		}
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if r.Method != "HEAD" && size <= limit {
			_, _ = w.Write(bytes.Repeat([]byte("X"), size))
		}
	}), nil)
	raw := f.rpc.PluginAssetHandler()
	proxy := uishell.WailsAssets(raw)
	for _, tc := range []struct {
		method, path string
		status, size int
	}{
		{"GET", "/ok?token=browser", 200, 10}, {"HEAD", "/ok?token=browser", 200, 0}, {"GET", "/private", 403, 0},
		{"HEAD", "/large?token=browser", 502, 0}, {"HEAD", "/private", 403, 0},
		{"GET", "/max?token=browser", 200, limit}, {"GET", "/large?token=browser", 502, -1}, {"POST", "/ok", 405, 0},
		{"GET", "/truncated?token=browser", 502, -1}, {"GET", "/chunked?token=browser", 502, -1},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Cookie", "secret")
		proxy.ServeHTTP(contentTypeSniffer{w}, req)
		length := w.Header().Get("Content-Length")
		if w.Code == 502 && (bytes.Contains(w.Body.Bytes(), []byte("partial-secret")) || tc.method != "HEAD" && length != "" && length != strconv.Itoa(w.Body.Len()) || w.Header().Get("Content-Security-Policy") != "") {
			t.Fatalf("%s: incomplete upstream response leaked", tc.path)
		}
		if w.Code != tc.status || tc.size >= 0 && w.Body.Len() != tc.size || w.Code == 200 && w.Header().Get("Content-Security-Policy") != csp {
			t.Fatalf("%s %s: %d, %d bytes", tc.method, tc.path, w.Code, w.Body.Len())
		}
	}
	w := httptest.NewRecorder()
	raw.ServeHTTP(contentTypeSniffer{w}, httptest.NewRequest("GET", "/ok?token=browser", nil))
	if w.Code != 503 {
		t.Fatal("unknown writer was trusted")
	}
	f.DetachUI()
	w = httptest.NewRecorder()
	proxy.ServeHTTP(contentTypeSniffer{w}, httptest.NewRequest("GET", "/ok?token=browser", nil))
	if w.Code != 502 {
		t.Fatal("detached endpoint still live")
	}
	w = httptest.NewRecorder()
	proxy.ServeHTTP(contentTypeSniffer{w}, httptest.NewRequest("HEAD", "/ok?token=browser", nil))
	if w.Code != 502 || w.Body.Len() != 0 {
		t.Fatalf("stopped server HEAD: %d, %d bytes", w.Code, w.Body.Len())
	}
}

func TestAssetServerStopsDuringTransfer(t *testing.T) {
	f := setup(t)
	flushed := make(chan struct{})
	f.connect(t, &f.testApp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Header().Set("ETag", "incomplete")
		_, _ = w.Write([]byte("partial-secret"))
		w.(http.Flusher).Flush()
		close(flushed)
		<-r.Context().Done()
	}), nil)
	proxy := uishell.WailsAssets(f.rpc.PluginAssetHandler())
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		proxy.ServeHTTP(contentTypeSniffer{w}, httptest.NewRequest("GET", "/stream", nil))
		result <- w
	}()
	take(t, flushed)
	f.DetachUI()
	w := take(t, result)
	if w.Code != 502 || w.Header().Get("ETag") != "" || bytes.Contains(w.Body.Bytes(), []byte("partial-secret")) {
		t.Fatalf("interrupted asset committed: %d, %d bytes", w.Code, w.Body.Len())
	}
}

func TestEndpointBoundToHandshake(t *testing.T) {
	var secret, challenge, other coreipc.Token
	secret.Generate()
	challenge.Generate()
	other.Generate()
	endpoint := coreipc.AssetEndpoint{Address: "127.0.0.1:8080"}
	endpoint.Token.Generate()
	sealed, err := protocol.Seal(secret, challenge, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if ep, err := protocol.Open(secret, challenge, sealed); err != nil || ep != endpoint {
		t.Fatal("endpoint did not round-trip")
	}
	if _, err = protocol.Open(secret, other, sealed); err == nil {
		t.Fatal("accepted replay")
	}
	sealed[0] ^= 1
	if _, err = protocol.Open(secret, challenge, sealed); err == nil {
		t.Fatal("accepted tampered endpoint")
	}
}
