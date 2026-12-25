//go:build unix

package privsock

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareCreatesOwnerOnlyDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(filepath.Join(dir, "control.sock")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", info.Mode().Perm())
	}
}

func TestPrepareRejectsGroupWritableDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(filepath.Join(dir, "bridge.sock")); err == nil {
		t.Fatal("expected group-writable directory to be rejected")
	}
}

func TestPrepareRejectsSymlinkDirectory(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(filepath.Join(linkDir, "bridge.sock")); err == nil {
		t.Fatal("expected symlink directory to be rejected")
	}
}

func TestChooseSocketPathSkipsGroupWritableAndUnsafeAncestors(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "vm")
	if err := os.Mkdir(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	// Missing leaf under a group-writable ancestor must also be rejected.
	unsafeMissing := filepath.Join(shared, "nested", "bridge.sock")
	if Suitable(filepath.Dir(unsafeMissing)) {
		t.Fatal("expected missing leaf under group-writable ancestor to be unsuitable")
	}
	private := filepath.Join(base, "run")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(private, "s", "rg-test.sock")
	got := ChooseSocketPath([]string{
		filepath.Join(shared, "bridge.sock"),
		unsafeMissing,
		want,
	})
	if got != want {
		t.Fatalf("ChooseSocketPath = %q, want %q", got, want)
	}
	if !Suitable(private) || Suitable(shared) {
		t.Fatalf("Suitable(private)=%v Suitable(shared)=%v", Suitable(private), Suitable(shared))
	}
}

func TestControlSocketPathFallsBackUnderLongEnvDirs(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), "very-long-workspace-prefix", "reims-go-ci-temporary-session-directory")
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(longDir, "xdg-runtime"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(longDir, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(longDir, "xdg-cache"))
	t.Setenv("TMPDIR", longDir)

	got := ControlSocketPath("4b0e1c19ca92d74b", "0bc786636cee0916")
	if len(got) > maxControlSocketPathLen {
		t.Fatalf("ControlSocketPath = %q (len %d), exceeds sun_path budget %d", got, len(got), maxControlSocketPathLen)
	}
	vmSock := VMSocketPath(longDir, longDir, "mac", "bridge.sock")
	if len(vmSock) > maxVMSocketPathLen {
		t.Fatalf("VMSocketPath = %q (len %d), exceeds sun_path budget %d", vmSock, len(vmSock), maxVMSocketPathLen)
	}
	if err := Prepare(vmSock); err != nil {
		t.Fatalf("Prepare(%q): %v", vmSock, err)
	}
}
