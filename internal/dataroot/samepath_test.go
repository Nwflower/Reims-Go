package dataroot

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSamePath(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()

	if SamePath("", "") || SamePath(dir, "") || SamePath("", dir) {
		t.Fatal("empty paths must not match")
	}
	if !SamePath(dir, "  "+dir+string(filepath.Separator)+".  ") {
		t.Fatalf("expected trimmed/cleaned paths to match: %q", dir)
	}
	if SamePath(dir, other) {
		t.Fatalf("distinct directories must not match: %q vs %q", dir, other)
	}

	nonexistent := filepath.Join(dir, "FutureRoot")
	if runtime.GOOS == "windows" {
		if !SamePath(nonexistent, strings.ToUpper(nonexistent)) {
			t.Fatal("Windows non-existent paths differing only by case must match")
		}
	}

	link := filepath.Join(other, "alias")
	if err := os.Symlink(dir, link); err == nil {
		if !SamePath(dir, link) {
			t.Fatalf("expected symlink %q to match target %q via os.SameFile", link, dir)
		}
	}
}
