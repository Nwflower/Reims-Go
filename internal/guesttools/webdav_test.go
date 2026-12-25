package guesttools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
)

func TestRegisterVMCleansChangedDAVCacheEntries(t *testing.T) {
	srv := NewServer(&memClipboard{})
	cfg := VMConfig{
		VMName: "mac", Token: "token", SharedDir: t.TempDir(), DriveSharingEnabled: true,
		SharedDrives: []string{"C", "D"}, DriveRoots: map[string]string{"C": t.TempDir(), "D": t.TempDir()},
	}
	srv.RegisterVM(cfg)
	r := httptest.NewRequest(http.MethodOptions, "/dav/mac/", nil)
	r.Header.Set("Authorization", "Bearer token")
	oldVM := srv.authenticate(r)
	for _, drive := range []string{"", "C", "D"} {
		if _, err := srv.getOrCreateDAVHandler(oldVM, drive); err != nil {
			t.Fatal(err)
		}
	}
	key := vmRegistryKey("", cfg.VMName)
	oldC := srv.davCache[key+"/drives/C"]
	cfg.SharedDir = t.TempDir()
	cfg.SharedDrives = []string{"C"}
	srv.RegisterVM(cfg)
	if len(srv.davCache) != 1 || srv.davCache[key+"/drives/C"] != oldC || !oldC.readOnly {
		t.Fatalf("cache after directory change and drive removal: %v", srv.davCache)
	}
	for _, drive := range []string{"", "D"} {
		if _, err := srv.getOrCreateDAVHandler(oldVM, drive); err == nil {
			t.Errorf("stale registration recreated cache for drive %q", drive)
		}
	}
	if len(srv.davCache) != 1 {
		t.Fatalf("stale registration changed cache: %v", srv.davCache)
	}
	cfg.DriveRoots["C"] = t.TempDir()
	srv.RegisterVM(cfg)
	if len(srv.davCache) != 0 {
		t.Fatalf("cache after drive root replacement: %v", srv.davCache)
	}
	if _, err := srv.getOrCreateDAVHandler(srv.authenticate(r), "C"); err != nil {
		t.Fatal(err)
	}
	cfg.DriveSharingEnabled = false
	srv.RegisterVM(cfg)
	if len(srv.davCache) != 0 {
		t.Fatalf("cache after disabling drive sharing: %v", srv.davCache)
	}
}

func TestServerWebDAVTransferBoundaries(t *testing.T) {
	root, driveC, driveD := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(root, "a", "original.txt"), filepath.Join(driveC, "drive.txt")} {
		if err := os.WriteFile(file, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewServer(&memClipboard{})
	srv.RegisterVM(VMConfig{
		VMName: "mac", Token: "token", SharedDir: root, DriveSharingEnabled: true,
		SharedDrives: []string{"C", "D"}, DriveRoots: map[string]string{"C": driveC, "D": driveD},
	})
	transfer := func(method, src, dst string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, src, nil)
		r.Header.Set("Authorization", "Bearer token")
		r.Header.Set("Destination", dst)
		w := httptest.NewRecorder()
		srv.handleWebDAV(w, r)
		if w.Code != want {
			t.Errorf("%s %q to %q: status=%d, want %d", method, src, dst, w.Code, want)
		}
	}
	for _, method := range []string{"COPY", "MOVE"} {
		for _, dst := range []string{
			"/dav/mac/drives/C/copied", "/dav/mac/drives/", "/dav/mac/tmp/../%64rives/C/copied",
			"/dav/macos/copied", "/dav/mac/../other/copied", "http://example.com/dav/other/copied",
			"/dav/mac/a/", "/dav/mac/%61", "/dav/mac/a/sub", "/dav/mac/tmp/../a/sub",
		} {
			transfer(method, "/dav/mac/a/", dst, http.StatusForbidden)
		}
		if runtime.GOOS == "windows" {
			transfer(method, "/dav/mac/a", "/dav/mac/A/sub", http.StatusForbidden)
		}
		for _, dst := range []string{"/dav/mac/copied", "/dav/mac/drives/D/copied", "/dav/other/drives/C/copied"} {
			transfer(method, "/dav/mac/drives/C/drive.txt", dst, http.StatusForbidden)
		}
		transfer(method, "/dav/mac/drives/C/drive.txt", "/dav/mac/drives/C/copied", http.StatusMethodNotAllowed)
	}
	for dir, count := range map[string]int{root: 1, filepath.Join(root, "a"): 1, driveC: 1, driveD: 0} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != count {
			t.Errorf("unexpected contents in %q: %v, %v", dir, entries, err)
		}
	}
	transfer("COPY", "/dav/mac/a/", "http://example.com/dav/mac/ab/", http.StatusCreated)
	transfer("MOVE", "/dav/mac/ab/", "/dav/mac/renamed/", http.StatusCreated)
	for _, dir := range []string{"a", "renamed"} {
		if data, err := os.ReadFile(filepath.Join(root, dir, "original.txt")); err != nil || string(data) != "original" {
			t.Errorf("content of %q: %q, %v", dir, data, err)
		}
	}
}

func TestDefaultWebDAVPreflightsOverwrite(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "parent")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(file, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(&memClipboard{})
	srv.RegisterVM(VMConfig{VMName: "mac", Token: "token", SharedDir: root})
	for _, tc := range []struct {
		method, src, dst string
		status           int
	}{
		{"MOVE", "missing.txt", "parent/source.txt", http.StatusNotFound},
		{"COPY", "missing.txt", "parent/source.txt", http.StatusNotFound},
		{"MOVE", "parent/source.txt", "parent", http.StatusForbidden},
		{"COPY", "parent/source.txt", "parent", http.StatusForbidden},
		{"MOVE", "parent/source.txt", "parent/../parent", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, "/dav/mac/"+tc.src, nil)
		req.Header.Set("Authorization", "Bearer token")
		req.Header.Set("Destination", "/dav/mac/"+tc.dst)
		req.Header.Set("Overwrite", "T")
		w := httptest.NewRecorder()
		srv.handleWebDAV(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s to %s: status=%d, want %d", tc.method, tc.src, tc.dst, w.Code, tc.status)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "original" {
			t.Fatalf("%s %s to %s changed existing file: %q, %v", tc.method, tc.src, tc.dst, data, err)
		}
	}
	if runtime.GOOS == "windows" {
		fs, err := rootfs.NewRootWebDAVFS(rootfs.ConfigureSharedRoot(root), false, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(fs.CheckTransfer("parent/source.txt", "PARENT"), os.ErrPermission) {
			t.Error("ancestor identity did not recognize a differently cased path")
		}
	}
}

func TestDefaultWebDAVPropfindDepth(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "child", "grandchild.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(&memClipboard{})
	srv.RegisterVM(VMConfig{VMName: "mac", Token: "token", SharedDir: root})
	for _, tc := range []struct {
		depth     string
		status    int
		wantChild bool
	}{
		{"", http.StatusMultiStatus, true},
		{"0", http.StatusMultiStatus, false},
		{"1", http.StatusMultiStatus, true},
		{"infinity", http.StatusBadRequest, false},
		{"2", http.StatusBadRequest, false},
	} {
		r := httptest.NewRequest("PROPFIND", "/dav/mac/", nil)
		r.Header.Set("Authorization", "Bearer token")
		if tc.depth != "" {
			r.Header.Set("Depth", tc.depth)
		}
		w := httptest.NewRecorder()
		srv.handleWebDAV(w, r)
		body := w.Body.String()
		if w.Code != tc.status || strings.Contains(body, "/child/") != tc.wantChild || strings.Contains(body, "grandchild.txt") {
			t.Errorf("Depth %q: status=%d, body=%s", tc.depth, w.Code, body)
		}
	}
}

func TestServerWebDAVAuthAndOperations(t *testing.T) {
	tmp := t.TempDir()
	vmDir := filepath.Join(tmp, "vm")
	if err := os.Mkdir(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sharedDir := filepath.Join(tmp, "shared")
	srv := NewServer(&memClipboard{})
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())

	cfg, err := LoadOrCreateVMConfig(vmDir, "dev-mac", sharedDir, port)
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(cfg)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	doDAV := func(method, reqPath string, auth bool, body io.Reader) *http.Response {
		req, err := http.NewRequest(method, base+reqPath, body)
		if err != nil {
			t.Fatal(err)
		}
		if auth {
			req.SetBasicAuth("reims", cfg.Token)
		}
		if method == "PROPFIND" {
			req.Header.Set("Depth", "1")
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Unauthenticated request gets 401 with Basic challenge.
	r := doDAV("PROPFIND", "/dav/dev-mac/", false, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized || !strings.Contains(r.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("unauth WebDAV: status=%d www-auth=%q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
	}

	// Cross-VM path is forbidden even with valid token.
	r = doDAV("PROPFIND", "/dav/other-vm/", true, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-VM WebDAV: status=%d, want 403", r.StatusCode)
	}

	// PUT -> GET -> PROPFIND -> DELETE over WebDAV Basic auth.
	r = doDAV("PUT", "/dav/dev-mac/hello.txt", true, strings.NewReader("webdav live data"))
	r.Body.Close()
	if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK && r.StatusCode != http.StatusNoContent {
		t.Fatalf("WebDAV PUT status=%d", r.StatusCode)
	}
	if diskBytes, err := os.ReadFile(filepath.Join(sharedDir, "hello.txt")); err != nil || string(diskBytes) != "webdav live data" {
		t.Fatalf("host shared file mismatch: err=%v body=%q", err, string(diskBytes))
	}
	r = doDAV("PROPFIND", "/dav/dev-mac/", true, nil)
	propBody, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusMultiStatus || !strings.Contains(string(propBody), "hello.txt") {
		t.Fatalf("WebDAV PROPFIND: status=%d body=%s", r.StatusCode, string(propBody))
	}
	r = doDAV("DELETE", "/dav/dev-mac/hello.txt", true, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusNoContent && r.StatusCode != http.StatusOK {
		t.Fatalf("WebDAV DELETE status=%d", r.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(sharedDir, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected file to be deleted on host")
	}
}
