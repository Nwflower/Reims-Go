package guesttools

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fileReceiptTestToken = "clipboard-test-token"

func fileReceiptFixture(t *testing.T) (*Server, *memClipboard, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "selected.txt")
	if err := os.WriteFile(file, []byte("selected file"), 0o600); err != nil {
		t.Fatal(err)
	}
	clip := &memClipboard{}
	clip.WriteFiles([]string{file})
	return newClipboardTestServer(clip), clip, file
}

func fileReceiptGET(srv *Server, token string, optIn bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/v1/clipboard?accept=files", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if optIn {
		r.Header.Set(fileClipboardReceiptHeader, "1")
	}
	w := httptest.NewRecorder()
	srv.handleClipboard(w, r)
	return w
}

func postFileReceipt(srv *Server, token string, offer http.Header) int {
	r := httptest.NewRequest(http.MethodPost, fileClipboardAppliedPath, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	for _, key := range []string{"X-Clip-Seq", "X-Clip-Hash", fileClipboardRequestHeader} {
		r.Header.Set(key, offer.Get(key))
	}
	w := httptest.NewRecorder()
	srv.dispatchDynamicRoute(fileClipboardAppliedPath, "clipboard")(w, r)
	return w.Code
}

func TestFileClipboardReceiptOnlyMarksOptedInFileSelection(t *testing.T) {
	srv, clip, _ := fileReceiptFixture(t)
	original := fileReceiptGET(srv, fileReceiptTestToken, false)
	if original.Code != http.StatusOK || original.Header().Get("X-Clip-Kind") != "files" ||
		original.Header().Get(fileClipboardRequestHeader) != "" {
		t.Fatalf("unexpected legacy response: %d %v", original.Code, original.Header())
	}
	offer := fileReceiptGET(srv, fileReceiptTestToken, true)
	request := offer.Header().Get(fileClipboardRequestHeader)
	if offer.Code != http.StatusOK || len(request) != 26 || offer.Body.String() != original.Body.String() ||
		offer.Header().Get("X-Reims-Clipboard-Request") != "" {
		t.Fatalf("unexpected negotiated response: %d %v", offer.Code, offer.Header())
	}
	duplicate := fileReceiptGET(srv, fileReceiptTestToken, true)
	if duplicate.Header().Get(fileClipboardRequestHeader) != request ||
		duplicate.Header().Get("X-Clip-Seq") != offer.Header().Get("X-Clip-Seq") {
		t.Fatalf("the same selection did not retain its receipt: %v", duplicate.Header())
	}
	for _, result := range []int{postFileReceipt(srv, fileReceiptTestToken, offer.Header()),
		postFileReceipt(srv, fileReceiptTestToken, duplicate.Header())} {
		if result != http.StatusNoContent {
			t.Fatalf("receipt or its retry got %d, want 204", result)
		}
	}
	if got := srv.ClipboardDiagnostics().HostToGuestFilesAppliedCount; got != 1 {
		t.Fatalf("host-to-guest file applications counted %d, want 1", got)
	}
	if err := clip.WriteText("a new text selection"); err != nil {
		t.Fatal(err)
	}
	if text := fileReceiptGET(srv, fileReceiptTestToken, true); text.Code != http.StatusOK ||
		text.Header().Get("X-Clip-Kind") != "text" || text.Header().Get(fileClipboardRequestHeader) != "" {
		t.Fatalf("unexpected text clipboard negotiation: %d %v", text.Code, text.Header())
	}
}

func TestFileClipboardReceiptRejectsWrongVMAndStaleRevision(t *testing.T) {
	srv, clip, file := fileReceiptFixture(t)
	srv.RegisterVM(VMConfig{VMName: "other", Token: "other-token"})
	first := fileReceiptGET(srv, fileReceiptTestToken, true).Header()
	other := fileReceiptGET(srv, "other-token", true).Header()
	if first.Get(fileClipboardRequestHeader) == other.Get(fileClipboardRequestHeader) {
		t.Fatal("receipt ID did not distinguish VM registrations")
	}
	if code := postFileReceipt(srv, "other-token", first); code != http.StatusConflict {
		t.Fatalf("cross-VM receipt got %d, want 409", code)
	}
	if code := postFileReceipt(srv, "invalid-token", first); code != http.StatusUnauthorized {
		t.Fatalf("unauthorized receipt got %d, want 401", code)
	}
	fake := first.Clone()
	fake.Set("X-Clip-Hash", strings.Repeat("0", 64))
	if code := postFileReceipt(srv, fileReceiptTestToken, fake); code != http.StatusConflict {
		t.Fatalf("incorrect hash got %d, want 409", code)
	}
	fake.Set(fileClipboardRequestHeader, "invalid")
	if code := postFileReceipt(srv, fileReceiptTestToken, fake); code != http.StatusBadRequest {
		t.Fatalf("malformed receipt ID got %d, want 400", code)
	}
	clip.WriteFiles([]string{file})
	if code := postFileReceipt(srv, fileReceiptTestToken, first); code != http.StatusConflict {
		t.Fatalf("outdated Windows clipboard sequence got %d, want 409", code)
	}
	second := fileReceiptGET(srv, fileReceiptTestToken, true).Header()
	if first.Get(fileClipboardRequestHeader) == second.Get(fileClipboardRequestHeader) ||
		first.Get("X-Clip-Seq") == second.Get("X-Clip-Seq") {
		t.Fatal("copying the same file again did not generate an independent receipt")
	}
	if code := postFileReceipt(srv, fileReceiptTestToken, second); code != http.StatusNoContent {
		t.Fatalf("current receipt got %d, want 204", code)
	}
}

func TestFileClipboardReceiptFollowsRegistrationAndPolicy(t *testing.T) {
	srv, _, _ := fileReceiptFixture(t)
	first := fileReceiptGET(srv, fileReceiptTestToken, true).Header()
	srv.RegisterVM(VMConfig{VMName: "clipboard-test", Token: fileReceiptTestToken})
	if code := postFileReceipt(srv, fileReceiptTestToken, first); code != http.StatusConflict {
		t.Fatalf("receipt from previous registration got %d, want 409", code)
	}
	current := fileReceiptGET(srv, fileReceiptTestToken, true).Header()
	policy := DefaultClipboardPolicy()
	policy.SyncFiles = false
	srv.SetVMClipboardPolicy("clipboard-test", &policy)
	if code := postFileReceipt(srv, fileReceiptTestToken, current); code != http.StatusConflict {
		t.Fatalf("receipt with file sharing disabled got %d, want 409", code)
	}
	srv.SetVMClipboardPolicy("clipboard-test", nil)
	if code := postFileReceipt(srv, fileReceiptTestToken, current); code != http.StatusConflict {
		t.Fatalf("receipt survived file policy withdrawal, got %d", code)
	}
	fresh := fileReceiptGET(srv, fileReceiptTestToken, true).Header()
	srv.SetClipboardActive(false)
	if srv.HasRoute(fileClipboardAppliedPath) {
		t.Fatal("receipt route survived clipboard deactivation")
	}
	srv.SetClipboardActive(true)
	if code := postFileReceipt(srv, fileReceiptTestToken, fresh); code != http.StatusConflict {
		t.Fatalf("receipt survived clipboard deactivation, got %d", code)
	}
	if got := srv.ClipboardDiagnostics().HostToGuestFilesAppliedCount; got != 0 {
		t.Fatalf("invalid or deactivated acknowledgments incremented the counter: %d", got)
	}
}
