package guesttools

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestClipboardFilesRejectRedirectedAncestor(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "parent")
	folder := filepath.Join(parent, "nested", "folder")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "copied.txt")
	if err := os.WriteFile(file, []byte("copied"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{file, folder}
	entries := prepareClipboardFiles(paths)
	fsys := &dropWebDAVFS{store: newDropShareStore(), allowClipboard: func() bool { return true }}
	if len(entries) != len(paths) || !fsys.store.ensure("clip", entries) {
		t.Fatalf("initial clipboard entries: %+v", entries)
	}

	// Point a higher ancestor at the very same objects. Leaf identity and
	// metadata still match the original selection.
	saved := filepath.Join(dir, "saved")
	if err := os.Rename(parent, saved); err != nil {
		t.Fatal(err)
	}
	makeSharedTestLink(t, saved, parent)
	if data, err := os.ReadFile(file); err != nil || string(data) != "copied" {
		t.Fatalf("redirected test file: %q, %v", data, err)
	}
	if got := prepareClipboardFiles(paths); len(got) != 0 {
		t.Errorf("clipboard accepted redirected paths: %+v", got)
	}
	list, err := fsys.OpenFile(t.Context(), "/clip", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer list.Close()
	if entries, err := list.Readdir(-1); err != nil || len(entries) != 0 {
		t.Errorf("redirected entries in WebDAV listing: %v, %v", entries, err)
	}
	for _, rel := range []string{"copied.txt", "folder", "folder/copied.txt"} {
		if _, err := fsys.Stat(t.Context(), "/clip/"+rel); !errors.Is(err, os.ErrPermission) {
			t.Errorf("WebDAV Stat(%q): %v", rel, err)
		}
		resp := httptest.NewRecorder()
		serveDropFile(fsys, resp, httptest.NewRequest(http.MethodGet, "/", nil), "clip", rel)
		if resp.Code != http.StatusForbidden {
			t.Errorf("direct read %q: %d %q", rel, resp.Code, resp.Body)
		}
	}
}
