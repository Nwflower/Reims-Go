//go:build linux

package host

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	hostpkg "github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestLinuxSuggestDataRootsAvoidWindowsLayouts(t *testing.T) {
	choices := SuggestDataRoots()
	if len(choices) == 0 {
		t.Fatal("expected at least one Linux data-root suggestion")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "reims-go-data")
	foundHome := false
	for _, choice := range choices {
		if strings.Contains(choice.Path, string(filepath.Separator)+"Data"+string(filepath.Separator)+"reims-go") {
			t.Fatalf("Linux suggestion used a Windows layout: %q", choice.Path)
		}
		if choice.Path == want {
			foundHome = true
		}
	}
	if !foundHome {
		t.Fatalf("missing default %q in %#v", want, choices)
	}
	recommendedWritable := false
	for _, choice := range choices {
		if choice.Writable != dataRootSuggestionWritable(choice.Path) {
			t.Fatalf("writable flag mismatch for %q: %+v", choice.Path, choice)
		}
		if choice.Recommended {
			if !choice.Writable {
				t.Fatalf("recommended an unwritable data root: %#v", choice)
			}
			recommendedWritable = true
		}
		if choice.Path == "/root/reims-go-data" && choice.Writable {
			t.Fatalf("marked root-only data folder writable: %#v", choice)
		}
	}
	if !recommendedWritable {
		t.Fatalf("missing a writable recommended data root: %#v", choices)
	}
}

func TestLinuxSuggestDataRootsDoesNotWriteProbeFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	before, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	_ = SuggestDataRoots()
	after, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("SuggestDataRoots wrote into the home directory: before=%d after=%d", len(before), len(after))
	}
}

func TestLinuxCheckDataRootRejectsReadOnlyFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "readonly")
	if err := os.Mkdir(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := CheckWritable(dir); err == nil {
		t.Skip("current user can write a 0555 directory")
	}
	check := CheckDataRoot(dir, i18n.EnUS)
	if check.Error == "" {
		t.Fatalf("CheckDataRoot = %+v, want a writability error", check)
	}
}

func TestLinuxListDrivesIncludesRoot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux mounts")
	}
	found := false
	for _, drive := range hostpkg.ListDrives() {
		if drive.Root == "/" && drive.System {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListDrives = %#v, want the root filesystem", hostpkg.ListDrives())
	}
}
