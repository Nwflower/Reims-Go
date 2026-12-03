package guesttools

import (
	"archive/tar"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestClipboardArchiveUsesAuthorizedSelection(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "素材")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		filepath.Join(folder, "hello.txt"):    "hola",
		filepath.Join(root, "selected.txt"):   "windows",
		filepath.Join(root, "unselected.txt"): "sibling",
	} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	srv := newClipboardTestServer(&memClipboard{})
	srv.RegisterVM(VMConfig{VMName: "other", Token: "other-token"})
	entries := []DropShareEntry{
		{Name: "素材", HostPath: folder, IsDir: true},
		{Name: "selected.txt", HostPath: filepath.Join(root, "selected.txt")},
	}
	if !srv.ensureClipboardShare("clipboard-test", "clip-test", entries) ||
		!srv.RegisterDropShare("clipboard-test", "manual-drop", entries) {
		t.Fatal("could not register shares")
	}
	get := func(id, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/v1/clipboard?format=tar&drop_id="+id, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.handleClipboard(w, r)
		return w
	}
	const token = "clipboard-test-token"
	w := get("clip-test", token)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-tar" ||
		w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Fatalf("archive GET: status %d, headers %v, body size %d", w.Code, w.Header(), w.Body.Len())
	}
	tr := tar.NewReader(w.Body)
	for _, entry := range []struct{ name, body string }{
		{"素材/", ""}, {"素材/hello.txt", "hola"}, {"selected.txt", "windows"},
	} {
		h, err := tr.Next()
		if err != nil || h.Name != entry.name {
			t.Fatalf("want archive entry %q, got %v (%v)", entry.name, h, err)
		}
		data, err := io.ReadAll(tr)
		if err != nil || string(data) != entry.body {
			t.Fatalf("archive entry %s: %q (%v)", h.Name, data, err)
		}
	}
	if h, err := tr.Next(); err != io.EOF {
		t.Fatalf("expected end of archive, got %v (%v)", h, err)
	}
	for _, tc := range []struct {
		id, token string
		code      int
	}{
		{"manual-drop", token, http.StatusNotFound},
		{"clip-test", "other-token", http.StatusNotFound},
		{"clip-test", "invalid", http.StatusUnauthorized},
	} {
		if w := get(tc.id, tc.token); w.Code != tc.code {
			t.Fatalf("archive %s for %s: %d, want %d", tc.id, tc.token, w.Code, tc.code)
		}
	}
	policy := DefaultClipboardPolicy()
	policy.MaxFileBytes = 1 << 20
	srv.SetGlobalClipboardPolicy(policy)
	if err := os.Truncate(entries[1].HostPath, int64(policy.MaxFileBytes)); err != nil {
		t.Fatal(err)
	}
	if w := get("clip-test", token); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize archive: %d", w.Code)
	}
	policy.SyncFiles = false
	srv.SetVMClipboardPolicy("clipboard-test", &policy)
	if w := get("clip-test", token); w.Code != http.StatusForbidden {
		t.Fatalf("file sync disabled: %d", w.Code)
	}
}
