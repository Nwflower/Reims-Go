package guesttools

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDelayedMutationInvalidatesNewRegistration(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			s := NewTransportServer(nil)
			cfg := VMConfig{VMName: "sync", Token: "token", SharedDir: t.TempDir()}
			s.RegisterVM(cfg)
			// Pause at the dispatch boundary in handleFile with the original
			// authenticated snapshot and its already-open root.
			old := s.authenticateToken(cfg.Token)
			root, err := os.OpenRoot(cfg.SharedDir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			const name, data = "entry", "body"
			req := httptest.NewRequest(method, "/v1/file?path="+name, strings.NewReader(data))
			if method == http.MethodDelete {
				if err := root.WriteFile(name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				info, err := root.Stat(name)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("If-Match", syncFileTag(info))
				req.Header.Set(syncDigestHeader, fmt.Sprintf("%x", sha256.Sum256([]byte(data))))
			}

			s.RegisterVM(cfg)
			s.RegisterVM(VMConfig{VMName: "peer", Token: "peer", SharedDir: cfg.SharedDir})
			s.RegisterVM(VMConfig{VMName: "other", Token: "other", SharedDir: t.TempDir()})
			list := func(token, tag string, want int) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(http.MethodGet, "/v1/files?sync=1", nil)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("If-None-Match", tag)
				w := httptest.NewRecorder()
				s.handleListFiles(w, r)
				if w.Code != want || w.Header().Get("ETag") == "" {
					t.Fatalf("%s listing: got %d, want %d, headers %v", token, w.Code, want, w.Header())
				}
				return w
			}
			tags := make(map[string]string)
			for _, token := range []string{cfg.Token, "peer", "other"} {
				tags[token] = list(token, "", 200).Header().Get("ETag")
				list(token, tags[token], 304)
			}
			w := httptest.NewRecorder()
			if method == http.MethodPut {
				s.writeSharedFile(w, req, root, name, true, old.manifest)
			} else {
				s.readSharedFile(w, req, root, name, true, old.manifest)
			}
			if w.Code >= 300 || old.manifest.revision.Load() != 1 {
				t.Fatalf("delayed %s: %d %s", method, w.Code, w.Body)
			}
			for _, token := range []string{cfg.Token, "peer"} {
				res := list(token, tags[token], 200)
				if strings.Contains(res.Body.String(), name) != (method == http.MethodPut) {
					t.Fatalf("stale %s listing: %s", token, res.Body)
				}
			}
			list("other", tags["other"], 304)
			for _, name := range []string{cfg.VMName, "peer", "other"} {
				s.UnregisterVM(name)
			}
			if len(s.manifests) != 0 {
				t.Fatal("manifest index retained retired registrations")
			}
		})
	}
}

func TestSyncManifestConditionalRequests(t *testing.T) {
	s := NewTransportServer(nil)
	cfg := VMConfig{VMName: "sync", Token: "test", SharedDir: filepath.Join(t.TempDir(), "share")}
	s.RegisterVM(cfg)
	list := func(tag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/files?sync=1", nil)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set("If-None-Match", tag)
		res := httptest.NewRecorder()
		s.handleListFiles(res, req)
		if res.Code != want || res.Header().Get(syncScopeHeader) == "" || res.Header().Get("ETag") == "" {
			t.Fatalf("listing %d: %v, %s", res.Code, res.Header(), res.Body)
		}
		if want == 304 && (res.Body.Len() != 0 || res.Header().Get("ETag") != tag) {
			t.Fatal("invalid 304")
		}
		if want == 200 && res.Header().Get("ETag") == tag {
			t.Fatal("stale validator")
		}
		return res
	}
	first := list("", 200)
	tag := first.Header().Get("ETag")
	if err := os.WriteFile(filepath.Join(cfg.SharedDir, "external"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	list(tag, 304)
	cache := s.authenticateToken(cfg.Token).manifest
	cache.current.expires = time.Now().Add(-time.Second)
	updated := list(tag, 200)
	if !strings.Contains(updated.Body.String(), "external") {
		t.Fatal("missed external edit")
	}
	tag = updated.Header().Get("ETag")
	cache.current.expires = time.Time{}
	list(tag, 304)
	put := httptest.NewRequest(http.MethodPut, "/v1/file?path=created", strings.NewReader("body"))
	put.Header.Set("Authorization", "Bearer "+cfg.Token)
	w := httptest.NewRecorder()
	s.handleFile(w, put)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	tag = list(tag, 200).Header().Get("ETag")
	s.RegisterVM(cfg)
	tag = list(tag, 200).Header().Get("ETag")
	if err := os.Rename(cfg.SharedDir, cfg.SharedDir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cfg.SharedDir, 0700); err != nil {
		t.Fatal(err)
	}
	replaced := list(tag, 200)
	if replaced.Body.Len() != 0 || replaced.Header().Get(syncScopeHeader) == first.Header().Get(syncScopeHeader) {
		t.Fatal("manifest crossed root identity")
	}
}
