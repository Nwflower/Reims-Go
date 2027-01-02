package guesttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
)

func TestFolderShareRoutes(t *testing.T) {
	srv := NewTransportServer(&memClipboard{})
	if _, err := srv.Start(-1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(context.Background()) })
	cfg := VMConfig{VMName: "mac", Token: "folder-token", SharedDir: t.TempDir()}
	if err := json.Unmarshal([]byte(`{"shared_folders":[{"id":"a","name":"Read Only","host_path":"private","enabled":true}]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	root, writable := t.TempDir(), t.TempDir()
	cfg.ResolvedFolders = []ResolvedSharedFolder{
		{ID: "b", Name: " .Work| Files:\n", RootPath: writable, Writable: true},
		{ID: "a", Name: cfg.SharedFolders[0].Name, RootPath: root, Writable: cfg.SharedFolders[0].Writable},
	}
	srv.RegisterVM(cfg)
	if err := os.Mkdir(filepath.Join(cfg.SharedDir, "folders"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(writable, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(cfg.SharedDir, "folders", "hello"): "default",
		filepath.Join(root, "hello"):                     "custom",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	do := func(method, path string, status int, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader("updated"))
		req.SetBasicAuth("reims", cfg.Token)
		if len(headers) == 2 {
			req.Header.Set(headers[0], headers[1])
		}
		if method != "PUT" {
			req.Body = http.NoBody
		}
		res := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: got %d, want %d, body=%s", method, path, res.Code, status, res.Body)
		}
		return res
	}
	if got := do("GET", "/dav/mac/folders/hello", 200).Body.String(); got != "default" {
		t.Fatal(got)
	}
	if got := do("GET", "/dav-folders/mac/a/hello", 200).Body.String(); got != "custom" {
		t.Fatal(got)
	}
	do("GET", "/dav-folders/other/a/hello", 403)
	do("GET", "/v1/folders", 401, "Authorization", "Bearer invalid")
	do("POST", "/v1/folders", 405)
	do("PROPFIND", "/dav-folders/mac/a/", 207)
	do("PROPFIND", "/dav-folders/mac/a/", 207, "Depth", "0")
	do("PROPFIND", "/dav-folders/mac/a/", 400, "Depth", "infinity")
	headers := do("OPTIONS", "/dav-folders/mac/a/", 200).Header()
	if headers.Get("Allow") != "OPTIONS, GET, HEAD, PROPFIND" || headers.Get("DAV") != "1" {
		t.Fatal(headers)
	}
	for _, method := range []string{"PUT", "DELETE", "MKCOL", "MOVE", "COPY", "LOCK"} {
		do(method, "/dav-folders/mac/a/hello", 405)
	}
	for _, method := range []string{"MOVE", "COPY"} {
		for _, dst := range []string{"/dav/mac/folders/child", "/dav-folders/mac/a/child",
			"/dav-folders/other/b/child", "/dav-folders/mac/b/child", "/dav-folders/mac/b/child/nested"} {
			do(method, "/dav-folders/mac/b/child", 403, "Destination", dst)
		}
	}
	do("PUT", "/dav-folders/mac/b/child/file", 201)
	do("COPY", "/dav-folders/mac/b/child/file", 201, "Destination", "/dav-folders/mac/b/child/copy")
	do("MOVE", "/dav-folders/mac/b/child/missing", 404, "Destination", "/dav-folders/mac/b/child/copy")
	if got := do("GET", "/dav-folders/mac/b/child/copy", 200).Body.String(); got != "updated" {
		t.Fatalf("MOVE from a missing source changed the destination: %q", got)
	}
	res := do("GET", "/v1/folders", 200)
	folders := srv.vms[vmRegistryKey("", cfg.VMName)].resolvedFolders
	if want := fmt.Sprintf("a|ro|%d|Read Only\nb|rw|%d|Work Files\n", folders["a"].Generation, folders["b"].Generation); res.Body.String() != want || res.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("folders: %q, headers %v", res.Body, res.Header())
	}
	var response struct {
		Count int `json:"shared_folders_count"`
	}
	if err := json.Unmarshal(do("GET", "/v1/config", 200).Body.Bytes(), &response); err != nil || response.Count != 2 {
		t.Fatalf("config count = %d, %v", response.Count, err)
	}
	if res := do("GET", "/v1/ping", 200); !strings.Contains(res.Body.String(), `"custom-folders"`) {
		t.Fatal(res.Body.String())
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	do("GET", "/dav-folders/mac/a/hello", 404)
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed folder was recreated: %v", err)
	}
	srv.UnregisterVM(cfg.VMName)
	if len(srv.davCache) != 0 {
		t.Fatal(srv.davCache)
	}
}

func TestFolderShareGenerationRevokesOldSnapshot(t *testing.T) {
	srv := NewTransportServer(&memClipboard{})
	cfg := VMConfig{VMName: "mac", Token: "token", ResolvedFolders: []ResolvedSharedFolder{
		{ID: "work", Name: "Work", RootPath: t.TempDir(), Writable: true},
	}}
	srv.RegisterVM(cfg)
	const prefix = "/dav-folders/mac/work"
	req := httptest.NewRequest("PUT", prefix+"/hello", nil)
	req.Header.Set("Authorization", "Bearer token")
	oldVM := srv.authenticate(req)
	old := oldVM.resolvedFolders["work"]
	handler, err := srv.folderDAVHandler(oldVM, old, prefix)
	if err != nil {
		t.Fatal(err)
	}
	file, err := handler.FileSystem.OpenFile(t.Context(), "/hello", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cfg.ResolvedFolders[0].Writable = false
	srv.RegisterVM(cfg)
	if _, err := file.Write([]byte("stale")); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stale write: %v", err)
	}
	if err := handler.FileSystem.Mkdir(t.Context(), "/stale", 0o755); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stale directory creation: %v", err)
	}
	if _, err := srv.folderDAVHandler(oldVM, old, prefix); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stale handler creation: %v", err)
	}
	roVM := srv.authenticate(req)
	ro := roVM.resolvedFolders["work"]
	readHandler, err := srv.folderDAVHandler(roVM, ro, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if ro.Generation <= old.Generation || oldVM.resolvedFolders["work"] != old {
		t.Fatalf("unexpected generations or modified snapshot: %v %v", old, ro)
	}
	srv.RegisterVM(cfg)
	if got := srv.authenticate(req).resolvedFolders["work"].Generation; got != ro.Generation {
		t.Fatalf("unchanged registration changed generation to %d", got)
	}
	resolved := cfg.ResolvedFolders
	cfg.ResolvedFolders = nil
	srv.RegisterVM(cfg)
	if _, err := readHandler.FileSystem.Stat(t.Context(), "/"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("disabled folder remained accessible: %v", err)
	}
	cfg.ResolvedFolders = resolved
	srv.RegisterVM(cfg)
	if got := srv.authenticate(req).resolvedFolders["work"].Generation; got <= ro.Generation {
		t.Fatalf("restored folder has stale generation %d", got)
	}
}

func TestFolderDAVHandlerVerifiesOpenedRootOnConstruction(t *testing.T) {
	dir := t.TempDir()
	// This alias opens the same directory but fails the DOS-style path comparison.
	alias := dir + string(os.PathSeparator) + "."
	if root, err := rootfs.OpenSharedRoot(rootfs.SharedRoot{Path: alias, Canonical: alias}, false); err == nil {
		root.Close()
		t.Fatal("test path passed the legacy canonical path check")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewTransportServer(&memClipboard{})
	const name, id = "mac", "work"
	const prefix = "/dav-folders/mac/work"
	verifyErr := errors.New("volume identity mismatch")
	var calls int
	srv.RegisterVM(VMConfig{
		VMName: name, Token: "token",
		ResolvedFolders: []ResolvedSharedFolder{{ID: id, Name: "Work", RootPath: alias}},
		VerifyFolderRoot: func(root *os.Root, folder ResolvedSharedFolder) error {
			calls++
			opened, err := root.Stat(".")
			if err != nil {
				t.Fatal(err)
			}
			if folder.RootPath != alias || !os.SameFile(opened, info) {
				t.Fatalf("verified the wrong directory: %+v", folder)
			}
			if calls == 1 {
				return verifyErr
			}
			return nil
		},
	})
	vm := srv.vms[vmRegistryKey("", name)].vmSnapshot
	folder := vm.resolvedFolders[id]
	if _, err := srv.folderDAVHandler(vm, folder, prefix); !errors.Is(err, verifyErr) || calls != 1 {
		t.Fatalf("construction verification calls=%d, error=%v", calls, err)
	}
	handler, err := srv.folderDAVHandler(vm, folder, prefix)
	if err != nil || calls != 2 {
		t.Fatalf("construction with verified alias calls=%d, error=%v", calls, err)
	}
	if _, err := handler.FileSystem.Stat(t.Context(), "/"); err != nil || calls != 3 {
		t.Fatalf("request verification calls=%d, error=%v", calls, err)
	}
}
