package guesttools

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDropMountDenialFollowsFreshGuestHeartbeat(t *testing.T) {
	const maxAge = 15 * time.Second
	srv := NewTransportServer(nil)
	guest := VMConfig{VMName: "guest", Token: "guest-token"}
	peer := VMConfig{VMName: "peer", Token: "peer-token"}
	srv.RegisterVM(guest)
	srv.RegisterVM(peer)

	report := func(cfg VMConfig, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/status", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		w := httptest.NewRecorder()
		srv.handleStatus(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("guest heartbeat: status %d: %s", w.Code, w.Body)
		}
	}
	check := func(cfg VMConfig, connected, denied bool) {
		t.Helper()
		got := srv.Status(cfg.VMName, maxAge)
		if got.Connected != connected || got.DropMountDenied != denied {
			t.Fatalf("%s status: connected/denied = %t/%t, want %t/%t", cfg.VMName, got.Connected, got.DropMountDenied, connected, denied)
		}
	}

	check(guest, false, false)
	report(peer, `{}`)
	report(guest, `{"drop_mount_denied":true}`)
	check(guest, true, true)
	check(peer, true, false)

	// Clipboard or drop activity can keep the guest connected after its last heartbeat expires.
	srv.mu.Lock()
	vm := srv.vms[normalizeVMRegistryKey(guest.VMName)]
	vm.lastStatus = time.Now().Add(-2 * maxAge)
	srv.mu.Unlock()
	check(guest, true, false)

	report(guest, `{"drop_mount_denied":true}`)
	check(guest, true, true)
	report(guest, `{"drop_mount_denied":false}`)
	check(guest, true, false)
	report(guest, `{"drop_mount_denied":true}`)
	check(guest, true, true)
	report(guest, `{}`)
	check(guest, true, false)
}
