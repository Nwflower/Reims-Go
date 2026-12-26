package qmp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

func TestWindowsSocketName(t *testing.T) {
	// Generated with Rust Path::as_os_str().as_encoded_bytes() and vm.rs path_hash.
	for path, want := range map[string]string{
		`\\?\D:\虚拟机\Mäge`:  "a00a4b9d88914927.qmp",
		`\\?\C:\VMs\Mac`:   "d7f63517fc6aaa12.qmp",
		"x:/missing/路径/./": "4d67baa1bbe7fe4c.qmp",
	} {
		if got := socketName(path); got != want {
			t.Errorf("hash of %q = %s, want %s", path, got, want)
		}
	}
	dir := t.TempDir()
	canonical := canonicalSocketDir(dir)
	if !strings.HasPrefix(canonical, `\\?\`) || canonicalSocketDir(filepath.ToSlash(dir)+"/./") != canonical {
		t.Fatalf("expected a stable verbatim path for %q, got %q", dir, canonical)
	}
	missing := filepath.ToSlash(dir) + "/missing/./"
	if got := canonicalSocketDir(missing); got != missing {
		t.Fatalf("normalized missing path to %q", got)
	}
}

func TestWindowsSocketCandidates(t *testing.T) {
	const temp = `C:\tmp`
	const local = `C:\local`
	s := SocketLocation{Directory: "x:/missing/路径/./", Name: "mac", TempDir: temp}
	const name = "4d67baa1bbe7fe4c.qmp"
	short := filepath.Join(temp, "reims-ctl", name)
	own := SocketPath(s.Directory)
	t.Setenv("LOCALAPPDATA", local)
	want := []string{filepath.Join(local, "reims-ctl", "run", name), short, own}
	if got := s.Candidates(); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	t.Setenv("USERPROFILE", `C:\profile`)
	t.Setenv("LOCALAPPDATA", "relative")
	if got := s.Candidates()[0]; got != filepath.Join(`C:\profile\AppData\Local\reims-ctl\run`, name) {
		t.Fatalf("profile fallback = %q", got)
	}
	t.Setenv("LOCALAPPDATA", `C:\用户`)
	if got := s.Candidates(); !slices.Equal(got, []string{short, own}) {
		t.Fatalf("ASCII temp fallback = %q", got)
	}
	s.TempDir = `C:\临时`
	if got := s.Candidates()[0]; got != filepath.Join(`C:\用户\reims-ctl\run`, name) {
		t.Fatalf("both paths non-ASCII = %q", got)
	}
	s.TempDir = temp
	exact := local + strings.Repeat("x", 107-len(want[0]))
	t.Setenv("LOCALAPPDATA", exact)
	if got := s.Candidates()[0]; len(got) != 107 {
		t.Fatalf("107-byte socket path = %q", got)
	}
	t.Setenv("LOCALAPPDATA", exact+"x")
	if got := s.Candidates()[0]; got != short {
		t.Fatalf("overlong path fallback = %q", got)
	}
}

func TestWindowsResolveSocketOrder(t *testing.T) {
	t.Chdir(socketdir.New(t))
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", root)
	s := SocketLocation{Directory: ".", TempDir: "tmp"}
	paths := s.Candidates()
	if len(paths) != 3 {
		t.Skip("test directory too long or non-ASCII for a LocalAppData socket")
	}
	if got := s.Resolve(); got != paths[0] {
		t.Fatalf("default = %q, want %q", got, paths[0])
	}
	for i := len(paths) - 1; i >= 0; i-- {
		path := paths[i]
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := s.Resolve(); got != path {
			t.Fatalf("selected %q instead of %q", got, path)
		}
	}
	s.Reported = "reported.qmp"
	if got := s.Resolve(); got != s.Reported || s.Candidates()[0] != got {
		t.Fatalf("show path lost priority: %q", got)
	}
}
