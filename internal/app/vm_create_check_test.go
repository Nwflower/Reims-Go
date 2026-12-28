package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestCheckVMCreatePrerequisites(t *testing.T) {
	root := t.TempDir()
	a := &App{cfg: &config.Config{DataRoot: root}}
	iso := filepath.Join(root, "test.iso")
	if err := os.WriteFile(iso, []byte("iso-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing image blocks creation with an explicit error item.
	rep := a.CheckVMCreate("newvm", "", "", "linux", 2, 2048, 20)
	if rep.CanCreate {
		t.Fatal("expected can_create=false when no image is selected")
	}
	if !hasCheckError(rep, "image") {
		t.Fatalf("expected image error item, got %+v", rep.Checks)
	}

	// Invalid name blocks creation.
	rep = a.CheckVMCreate("bad/name", "local-iso", iso, "linux", 2, 2048, 20)
	if rep.CanCreate || !hasCheckError(rep, "name") {
		t.Fatalf("expected name error item, got %+v", rep.Checks)
	}

	// iOS page rejects a plain .iso.
	rep = a.CheckVMCreate("iosvm", "local-iso", iso, "ios", 2, 2048, 20)
	if rep.CanCreate || !hasCheckError(rep, "family") {
		t.Fatalf("expected family error for iso on iOS page, got %+v", rep.Checks)
	}

	// Valid local ISO on Linux page passes with report items.
	rep = a.CheckVMCreate("linuxvm", "local-iso", iso, "linux", 2, 2048, 20)
	if !rep.CanCreate {
		t.Fatalf("expected can_create=true, got %+v", rep.Checks)
	}
	if hasCheckError(rep, "image") || hasCheckError(rep, "name") || hasCheckError(rep, "family") {
		t.Fatalf("unexpected error item in passing report: %+v", rep.Checks)
	}
	if len(rep.Checks) < 5 {
		t.Fatalf("expected a full multi-item report, got %d items", len(rep.Checks))
	}
}

func hasCheckError(rep VMCreateCheckReport, key string) bool {
	for _, c := range rep.Checks {
		if c.Key == key && !c.OK && c.Level == "error" {
			return true
		}
	}
	return false
}
