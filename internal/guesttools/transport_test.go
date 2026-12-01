package guesttools

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransportClipboardToggleZeroResidueAndPolicy(t *testing.T) {
	tmp := t.TempDir()
	vmDir := filepath.Join(tmp, "vm")
	if err := os.Mkdir(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sharedDir := filepath.Join(tmp, "shared")
	clip := &memClipboard{kind: ClipText, data: []byte("initial")}

	srv := NewTransportServer(clip)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	cfg, err := LoadOrCreateVMConfig(vmDir, "mac1", sharedDir, port)
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(cfg)

	baseURL := "http://127.0.0.1:" + strconvItoa(port)
	doReq := func(method, path string, headers map[string]string, body string) *http.Response {
		req, err := http.NewRequest(method, baseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Initially disabled: zero route, zero watcher, 503 feature_disabled response.
	if srv.HasRoute("/v1/clipboard") || srv.IsClipboardWatcherRunning() {
		t.Fatal("expected clipboard route and watcher inactive on NewTransportServer")
	}
	resp := doReq(http.MethodGet, "/v1/clipboard", nil, "")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("disabled clipboard status = %d, want 503", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Enable clipboard live while server is running.
	srv.SetClipboardActive(true)
	if !srv.HasRoute("/v1/clipboard") {
		t.Fatal("expected /v1/clipboard route active")
	}
	// Verify /v1/config advertises clipboard_enabled=true.
	resp = doReq(http.MethodGet, "/v1/config", nil, "")
	var cfgResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&cfgResp)
	_ = resp.Body.Close()
	if cfgResp["clipboard_enabled"] != true {
		t.Fatalf("config clipboard_enabled = %v, want true", cfgResp["clipboard_enabled"])
	}

	// Per-VM direction override: host-to-guest blocks POST from guest.
	srv.SetVMClipboardPolicy("mac1", &ClipboardPolicy{
		Enabled:       true,
		Direction:     ClipboardHostToGuest,
		SyncImages:    false,
		MaxImageBytes: 1024,
	})
	resp = doReq(http.MethodPost, "/v1/clipboard", nil, "from-guest")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("host-to-guest POST status = %d, want 204", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Disable clipboard live: route gone, watcher stops cleanly, 503 returned.
	srv.SetClipboardActive(false)
	if srv.HasRoute("/v1/clipboard") {
		t.Fatal("expected /v1/clipboard route removed after disable")
	}
	deadline := time.Now().Add(2 * time.Second)
	for srv.IsClipboardWatcherRunning() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.IsClipboardWatcherRunning() {
		t.Fatal("expected clipboard watcher goroutine stopped after disable")
	}

	// Security middleware (§7.3): block Origin: null, cross-origin, Sec-Fetch-Dest: iframe.
	for _, hdr := range []map[string]string{
		{"Origin": "null"},
		{"Origin": "https://evil.example"},
		{"Sec-Fetch-Dest": "iframe"},
	} {
		r := doReq(http.MethodGet, "/v1/ping", hdr, "")
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("security header %v status = %d, want 403", hdr, r.StatusCode)
		}
		_ = r.Body.Close()
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
