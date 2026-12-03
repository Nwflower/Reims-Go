package amdhv

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func testArchive(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range names {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("test payload")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestLatestChangesOnlyOnSelectionAndLoadNeverRequestsNetwork(t *testing.T) {
	archive := testArchive(t, "AMDHV.kext/Contents/Info.plist", "AMDHV.kext/Contents/MacOS/AMDHV")
	var version, requests atomic.Int32
	version.Store(1)
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		v := version.Load()
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": fmt.Sprintf("v%d", v), "assets": []map[string]any{{"name": "AMDHV-latest-macos-x86_64.zip", "browser_download_url": base + "/asset", "digest": "sha256:" + sum(archive), "size": len(archive)}}})
		case strings.Contains(r.URL.Path, "/commits/v"):
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": strings.Repeat("a", 40)})
		case strings.HasSuffix(r.URL.Path, "/commits"):
			_ = json.NewEncoder(w).Encode([]map[string]string{{"sha": strings.Repeat(fmt.Sprint(v), 40)}})
		case r.URL.Path == "/asset":
			_, _ = w.Write(archive)
		case strings.HasSuffix(r.URL.Path, "/patches.plist"):
			_, _ = fmt.Fprintf(w, "patch release %d", v)
		case strings.HasSuffix(r.URL.Path, "/LICENSE"):
			_, _ = w.Write([]byte("MIT License; Copyright (c) 2026 Illia Haidai"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	base = server.URL
	source := Source{APIBase: base, RawBase: base, Client: server.Client()}
	cache := t.TempDir()
	first, warning, err := source.Latest(context.Background(), cache)
	if err != nil || warning != "" || first.Provenance.Tag != "v1" {
		t.Fatalf("first: %+v %s %v", first.Provenance, warning, err)
	}
	count := requests.Load()
	version.Store(2)
	loaded, err := Load(cache, first.Provenance)
	if err != nil || loaded.Provenance.Tag != "v1" || requests.Load() != count {
		t.Fatal("normal boot updated or fetched assets")
	}
	second, warning, err := source.Latest(context.Background(), cache)
	if err != nil || warning != "" || second.Provenance.Tag != "v2" || second.Provenance.PatchCommit == first.Provenance.PatchCommit {
		t.Fatalf("latest not updated: %+v %v", second.Provenance, err)
	}
	if err := os.WriteFile(filepath.Join(cache, second.Provenance.ArchiveSHA256+".zip"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(cache, second.Provenance); err == nil {
		t.Fatal("corrupted cache accepted")
	}
}

func TestArchiveRejectsTraversalAndMissingKext(t *testing.T) {
	for _, names := range [][]string{{"AMDHV.kext/../../outside"}, {"AMDHV.kext/Contents/Info.plist"}} {
		cache := t.TempDir()
		archive := testArchive(t, names...)
		patch, license := []byte("patch"), []byte("MIT")
		p := Provenance{ArchiveSHA256: sum(archive), PatchSHA256: sum(patch), LicenseSHA256: sum(license)}
		for name, data := range map[string][]byte{p.ArchiveSHA256 + ".zip": archive, p.PatchSHA256: patch, p.LicenseSHA256: license} {
			if err := os.WriteFile(filepath.Join(cache, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := assetsFrom(cache, p); err == nil {
			t.Fatalf("accepted invalid archive %v", names)
		}
	}
}
