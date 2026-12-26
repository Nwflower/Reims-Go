package guesttools

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
)

func makeSharedTestLink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create test junction: %v: %s", err, output)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestRootWebDAVFSBlocksExternalLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	local := filepath.Join(root, "local.txt")
	for _, file := range []string{secret, local} {
		if err := os.WriteFile(file, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "escape")
	makeSharedTestLink(t, outside, link)
	if data, err := os.ReadFile(filepath.Join(link, "secret.txt")); err != nil || string(data) != "original" {
		t.Fatalf("test link is not usable: %q, %v", data, err)
	}
	f, err := rootfs.NewRootWebDAVFS(rootfs.SharedRoot{Path: root}, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"/escape", "/escape/secret.txt"} {
		if _, err := f.Stat(ctx, name); err == nil {
			t.Errorf("Stat(%q) followed external link", name)
		}
		if file, err := f.OpenFile(ctx, name, os.O_RDONLY, 0); err == nil {
			file.Close()
			t.Errorf("OpenFile(%q) followed external link", name)
		}
		if err := f.RemoveAll(ctx, name); err == nil {
			t.Errorf("RemoveAll(%q) accepted external link", name)
		}
		if err := f.Rename(ctx, name, "/moved"); err == nil {
			t.Errorf("Rename(%q, /moved) accepted external link", name)
		}
		if err := f.Rename(ctx, "/local.txt", name); err == nil {
			t.Errorf("Rename(/local.txt, %q) accepted external link", name)
		}
	}
	if file, err := f.OpenFile(ctx, "/escape/new.txt", os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
		file.Close()
		t.Error("OpenFile created a file outside the root")
	}
	if err := f.Mkdir(ctx, "/escape/new-dir", 0o700); err == nil {
		t.Error("Mkdir created a directory outside the root")
	}
	if err := f.Rename(ctx, "/local.txt", "/escape/new.txt"); err == nil {
		t.Error("Rename created a file outside the root")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 || entries[0].Name() != "secret.txt" {
		t.Fatalf("external directory changed: %v, %v", entries, err)
	}
	for _, file := range []string{secret, local} {
		if data, err := os.ReadFile(file); err != nil || string(data) != "original" {
			t.Errorf("file %q changed: %q, %v", file, data, err)
		}
	}
}

func TestRootWebDAVFSRootOperationsAndLifetime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "share")
	ctx := context.Background()
	if _, err := rootfs.NewRootWebDAVFS(rootfs.SharedRoot{Path: root}, false, false, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open absent root: %v", err)
	}
	created, err := rootfs.NewRootWebDAVFS(rootfs.ConfigureSharedRoot(root), false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	f, err := rootfs.NewRootWebDAVFS(rootfs.SharedRoot{Path: root}, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat(ctx, "/"); err != nil || !info.IsDir() {
		t.Fatalf("Stat root: %v, %v", info, err)
	}
	file, err := f.OpenFile(ctx, "/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Readdir(-1); err != nil {
		t.Error(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		f.Mkdir(ctx, "/", 0o755), f.RemoveAll(ctx, "/sub/.."),
		f.Rename(ctx, "/", "/moved"), f.Rename(ctx, "/child", "/"),
	} {
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("root mutation: %v, want permission error", err)
		}
	}
	for _, name := range []string{"bad\x00path", `bad\path`} {
		if _, err := f.Stat(ctx, name); !errors.Is(err, os.ErrInvalid) {
			t.Errorf("Stat(%q): %v, want invalid path", name, err)
		}
	}
	if err := os.Rename(root, root+"-moved"); err != nil {
		t.Fatalf("rename an idle share directory: %v", err)
	}
	if _, err := f.Stat(ctx, "/"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat missing root: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root was recreated: %v", err)
	}
	if _, err := created.Stat(ctx, "/"); err != nil {
		t.Fatalf("recreate default shared directory: %v", err)
	}
	regularFile := filepath.Join(root, "file")
	if err := os.WriteFile(regularFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rootfs.NewRootWebDAVFS(rootfs.SharedRoot{Path: regularFile}, false, false, nil); err == nil {
		t.Error("regular file accepted as share root")
	}
}

func TestRootWebDAVFSVerifiesEveryOperation(t *testing.T) {
	var verificationError error
	f, err := rootfs.NewRootWebDAVFS(rootfs.SharedRoot{Path: t.TempDir()}, false, false, func() error { return verificationError })
	if err != nil {
		t.Fatal(err)
	}
	verificationError = errors.New("share no longer authorized")
	ctx := context.Background()
	_, statErr := f.Stat(ctx, "/")
	file, openErr := f.OpenFile(ctx, "/", os.O_RDONLY, 0)
	if file != nil {
		file.Close()
	}
	for _, err := range []error{
		statErr, openErr, f.Mkdir(ctx, "/dir", 0o755),
		f.RemoveAll(ctx, "/dir"), f.Rename(ctx, "/dir", "/moved"),
	} {
		if !errors.Is(err, verificationError) {
			t.Errorf("operation returned %v, want %v", err, verificationError)
		}
	}
}

func TestDefaultSharedRootRejectsRedirectAfterRegistration(t *testing.T) {
	for _, replaceParent := range []bool{false, true} {
		name := "root"
		if replaceParent {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			parent := filepath.Join(tmp, "parent")
			root := filepath.Join(parent, "share")
			outside := t.TempDir()
			outsideShare, replaced := outside, root
			if replaceParent {
				outsideShare, replaced = filepath.Join(outside, "share"), parent
				if err := os.Mkdir(outsideShare, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(outsideShare, "secret.txt"), []byte("external contents"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := NewServer(&memClipboard{})
			cfg := VMConfig{VMName: "mac", Token: "token", SharedDir: root}
			srv.RegisterVM(cfg)
			request := func(method, target string, handle http.HandlerFunc) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, target, strings.NewReader("changed"))
				r.Header.Set("Authorization", "Bearer token")
				w := httptest.NewRecorder()
				handle(w, r)
				return w
			}
			if w := request(http.MethodPut, "/dav/mac/inside.txt", srv.handleWebDAV); w.Code != http.StatusCreated {
				t.Fatalf("initialize WebDAV handler: status=%d, body=%q", w.Code, w.Body.String())
			}
			if err := os.Rename(replaced, replaced+"-original"); err != nil {
				t.Fatal(err)
			}
			makeSharedTestLink(t, outside, replaced)
			srv.RegisterVM(cfg)
			if w := request(http.MethodGet, "/v1/files", srv.handleListFiles); w.Code != http.StatusInternalServerError {
				t.Errorf("GET /v1/files: status=%d, body=%q", w.Code, w.Body.String())
			}
			for _, tc := range []struct {
				method, url string
				handler     http.HandlerFunc
			}{
				{http.MethodGet, "/dav/mac/secret.txt", srv.handleWebDAV},
				{http.MethodPut, "/dav/mac/new.txt", srv.handleWebDAV},
				{http.MethodGet, "/v1/file?path=secret.txt", srv.handleFile},
				{http.MethodPut, "/v1/file?path=new.txt", srv.handleFile},
			} {
				w := request(tc.method, tc.url, tc.handler)
				if w.Code < 400 || strings.Contains(w.Body.String(), "external contents") || strings.Contains(w.Body.String(), "\tsecret.txt") {
					t.Errorf("%s %s: status=%d, body=%q", tc.method, tc.url, w.Code, w.Body.String())
				}
			}
			if entries, err := os.ReadDir(outsideShare); err != nil || len(entries) != 1 || entries[0].Name() != "secret.txt" {
				t.Fatalf("external directory changed: %v, %v", entries, err)
			}
		})
	}
}

func TestDefaultSharedRootNormalizesExistingParentAlias(t *testing.T) {
	parent := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	makeSharedTestLink(t, parent, alias)
	root, err := rootfs.OpenSharedRoot(rootfs.ConfigureSharedRoot(filepath.Join(alias, "share")), true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("local.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "share", "local.txt")); err != nil {
		t.Fatal(err)
	}
}

type sharedReadFailureFS struct {
	fs.FS
}

func (f sharedReadFailureFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "blocked" {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrPermission}
	}
	return fs.ReadDir(f.FS, name)
}

func TestListSharedFilesSkipsUnavailableEntries(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("blocked", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"blocked/hidden.txt", "gone.txt", "visible.txt"} {
		if err := root.WriteFile(file, []byte("contents"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list, err := listSharedFiles(sharedReadFailureFS{root.FS()}, func(name string) (os.FileInfo, error) {
		if name == "gone.txt" {
			if err := root.Remove(name); err != nil {
				t.Fatal(err)
			}
		}
		return rootfs.StatDAVEntry(root, name)
	}, false)
	if err != nil || len(list) != 1 || list[0].name != "visible.txt" || list[0].info.Size() != int64(len("contents")) {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
}
