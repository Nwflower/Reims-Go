package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRelativeDataPathHandlesDirectoryAliasAndMissingSocket(t *testing.T) {
	base := t.TempDir()
	actual, alias := filepath.Join(base, "actual"), filepath.Join(base, "alias")
	if err := os.MkdirAll(filepath.Join(actual, "vm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, actual).CombinedOutput(); err != nil {
			t.Fatalf("create test junction: %v (%s)", err, out)
		}
	} else if err := os.Symlink(actual, alias); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	for _, name := range []string{"vm", filepath.Join("vm", "stopped.sock")} {
		if got, ok := RelativeDataPath(alias, filepath.Join(actual, name)); !ok || got != name {
			t.Fatalf("relative path=%q, %v, want %q", got, ok, name)
		}
	}
	if _, ok := RelativeDataPath(alias, filepath.Join(base, "actual-other", "vm")); ok {
		t.Fatal("sibling with a shared prefix falls outside the data root")
	}
}
