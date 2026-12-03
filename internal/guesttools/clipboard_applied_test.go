package guesttools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const clipboardReadyTestVM = "clipboard-test"

func clipboardOffer(t *testing.T, srv *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/clipboard"+query, nil)
	req.Header.Set("Authorization", "Bearer clipboard-test-token")
	req.Header.Set(clipboardAckHeader, "1")
	w := httptest.NewRecorder()
	srv.handleClipboard(w, req)
	return w
}

func sendClipboardApplied(srv *Server, offer http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, clipboardAppliedPath, nil)
	req.Header.Set("Authorization", "Bearer clipboard-test-token")
	for _, key := range []string{"X-Clip-Seq", "X-Clip-Hash", clipboardWindowHeader, clipboardRequestHeader} {
		req.Header.Set(key, offer.Get(key))
	}
	w := httptest.NewRecorder()
	srv.handleClipboardApplied(w, req)
	return w
}

func startGuestClipboardWait(t *testing.T, srv *Server) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	request := srv.clipNotifyChan()
	done := make(chan error, 1)
	go func() { done <- srv.WaitForGuestClipboard(ctx, clipboardReadyTestVM) }()
	select {
	case <-request:
	case err := <-done:
		t.Fatalf("paste did not request a clipboard snapshot: %v", err)
	case <-ctx.Done():
		t.Fatal("paste did not request a clipboard snapshot")
	}
	return done
}

func TestAppWindowClipboardWaitRequiresLatestAppliedOffer(t *testing.T) {
	clip := &memClipboard{kind: ClipText, data: []byte("first"), seq: 7}
	srv := newClipboardTestServer(clip)
	srv.SetWindowReporting(clipboardReadyTestVM, true)
	done := startGuestClipboardWait(t, srv)
	old := clipboardOffer(t, srv, "")
	if old.Code != http.StatusOK || old.Header().Get(clipboardAckHeader) != "1" {
		t.Fatalf("guest clipboard offer: %d %v", old.Code, old.Header())
	}

	request := srv.clipNotifyChan()
	if err := clip.WriteText("newest"); err != nil {
		t.Fatal(err)
	}
	if resp := sendClipboardApplied(srv, old.Header()); resp.Code != http.StatusConflict {
		t.Fatalf("stale acknowledgment got %d, want 409", resp.Code)
	}
	select {
	case <-request:
	case err := <-done:
		t.Fatalf("paste did not request the newest clipboard: %v", err)
	}
	latest := clipboardOffer(t, srv, "")
	if latest.Body.String() != "newest" || latest.Header().Get("X-Clip-Seq") != "8" || latest.Header().Get(clipboardAckHeader) != "1" {
		t.Fatalf("latest clipboard offer: %q %v", latest.Body.String(), latest.Header())
	}
	forged := latest.Header().Clone()
	forged.Set("X-Clip-Hash", strings.Repeat("0", 64))
	if resp := sendClipboardApplied(srv, forged); resp.Code != http.StatusConflict {
		t.Fatalf("unoffered acknowledgment got %d, want 409", resp.Code)
	}
	select {
	case err := <-done:
		t.Fatalf("clipboard wait returned with no applied offer: %v", err)
	default:
	}
	if resp := sendClipboardApplied(srv, latest.Header()); resp.Code != http.StatusNoContent {
		t.Fatalf("current acknowledgment got %d, want 204", resp.Code)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAppWindowClipboardRechecksSynchronizedValueForEveryPaste(t *testing.T) {
	srv := newClipboardTestServer(&memClipboard{kind: ClipText, data: []byte("unchanged"), seq: 7})
	srv.SetWindowReporting(clipboardReadyTestVM, true)
	first := clipboardOffer(t, srv, "")
	if first.Header().Get(clipboardAckHeader) != "" {
		t.Fatalf("ordinary synchronization should not ask for an acknowledgment: %v", first.Header())
	}
	query := "?since=" + url.QueryEscape(first.Header().Get("X-Clip-Hash")) + "&since_seq=7"
	if same := clipboardOffer(t, srv, query); same.Code != http.StatusNotModified || same.Header().Get(clipboardAckHeader) != "" {
		t.Fatalf("no pending paste should return 304: %d %v", same.Code, same.Header())
	}
	var previous http.Header
	for _, reopen := range []bool{false, false, true} {
		if reopen {
			srv.SetWindowReporting(clipboardReadyTestVM, false)
			srv.SetWindowReporting(clipboardReadyTestVM, true)
			if untouched := clipboardOffer(t, srv, query); untouched.Code != http.StatusNotModified {
				t.Fatalf("reopening a window should not reoffer an unchanged clipboard: %d", untouched.Code)
			}
		}
		done := startGuestClipboardWait(t, srv)
		current := clipboardOffer(t, srv, query)
		if current.Code != http.StatusOK || current.Header().Get(clipboardAckHeader) != "1" ||
			current.Header().Get(clipboardRecheckHeader) != "1" || current.Header().Get(clipboardRequestHeader) == "" {
			t.Fatalf("pending paste should request a non-writing recheck: %d %v", current.Code, current.Header())
		}
		if previous != nil {
			if current.Header().Get(clipboardRequestHeader) == previous.Get(clipboardRequestHeader) {
				t.Fatal("per-paste request ID was reused")
			}
			if resp := sendClipboardApplied(srv, previous); resp.Code != http.StatusConflict {
				t.Fatalf("previous paste acknowledgment got %d, want 409", resp.Code)
			}
		}
		if resp := sendClipboardApplied(srv, current.Header()); resp.Code != http.StatusNoContent {
			t.Fatalf("current paste acknowledgment got %d, want 204", resp.Code)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		previous = current.Header()
	}
}

func TestAppWindowClipboardWaitSkipsUnavailableHostPayload(t *testing.T) {
	clip := &memClipboard{seq: 7}
	srv := newClipboardTestServer(clip)
	srv.SetWindowReporting(clipboardReadyTestVM, true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := srv.WaitForGuestClipboard(ctx, clipboardReadyTestVM); err != nil {
		t.Fatalf("no host content should not delay Paste: %v", err)
	}
	if err := clip.WriteText("kept on host"); err != nil {
		t.Fatal(err)
	}
	policy := DefaultClipboardPolicy()
	policy.Direction = ClipboardGuestToHost
	srv.SetGlobalClipboardPolicy(policy)
	if err := srv.WaitForGuestClipboard(ctx, clipboardReadyTestVM); err != nil {
		t.Fatalf("guest-to-host policy should not delay Paste: %v", err)
	}
	if denied := clipboardOffer(t, srv, ""); denied.Code != http.StatusNoContent || denied.Header().Get(clipboardAckHeader) != "" {
		t.Fatalf("guest-to-host policy offered host data: %d %v", denied.Code, denied.Header())
	}
}

func TestAppWindowClipboardAcknowledgesOrdinaryFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.txt")
	if err := os.WriteFile(path, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		clip Clipboard
	}{
		{"png", &memClipboard{kind: ClipPNG, data: makeSamplePNG(t, 1, 2, 3), seq: 23}},
		{"files", &fileClipboardSnapshot{
			memClipboard: &memClipboard{seq: 23},
			payload:      ClipPayload{Kind: ClipFiles, Files: []string{path}},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := newClipboardTestServer(tt.clip)
			srv.SetWindowReporting(clipboardReadyTestVM, true)
			vm := srv.vms[normalizeVMRegistryKey(clipboardReadyTestVM)]
			vm.clipOverride = &pendingClipOverride{text: "temporary", hash: strings.Repeat("a", 64), servedCh: make(chan struct{})}
			done := startGuestClipboardWait(t, srv)
			if temporary := clipboardOffer(t, srv, "?accept=image,files"); temporary.Body.String() != "temporary" ||
				temporary.Header().Get(clipboardAckHeader) != "" {
				t.Fatalf("temporary text should not register an acknowledgment: %d %v", temporary.Code, temporary.Header())
			}
			ordinary := clipboardOffer(t, srv, "?accept=image,files")
			if ordinary.Code != http.StatusOK || ordinary.Header().Get("X-Clip-Kind") != tt.name ||
				ordinary.Header().Get(clipboardAckHeader) != "1" {
				t.Fatalf("ordinary %s was not offered for acknowledgment: %d %v", tt.name, ordinary.Code, ordinary.Header())
			}
			if resp := sendClipboardApplied(srv, ordinary.Header()); resp.Code != http.StatusNoContent {
				t.Fatalf("%s acknowledgment got %d, want 204", tt.name, resp.Code)
			}
			if err := <-done; err != nil {
				t.Fatalf("paste readiness after applying %s: %v", tt.name, err)
			}
		})
	}
}

func TestAppWindowClipboardPrepareHoldsInjectionLockUntilRelease(t *testing.T) {
	srv := newClipboardTestServer(&memClipboard{seq: 7})
	srv.SetWindowReporting(clipboardReadyTestVM, true)
	vm := srv.vms[normalizeVMRegistryKey(clipboardReadyTestVM)]
	vm.injectMu.Lock()
	blocked, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	_, err := srv.PrepareGuestClipboardPaste(blocked, clipboardReadyTestVM)
	cancel()
	vm.injectMu.Unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paste should be cancellable while text injection owns the clipboard: %v", err)
	}
	release, err := srv.PrepareGuestClipboardPaste(t.Context(), clipboardReadyTestVM)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if vm.injectMu.TryLock() {
		vm.injectMu.Unlock()
		t.Fatal("paste released the text injection lock before dispatch")
	}
	release()
	if !vm.injectMu.TryLock() {
		t.Fatal("paste release did not unlock the clipboard")
	}
	vm.injectMu.Unlock()
}
