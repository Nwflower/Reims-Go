package dataroot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/datamigrate"
)

func TestOpenRecoversInterruptedRuntimeReplacementOnWritableRootOnly(t *testing.T) {
	t.Run("writable_root_restores_backup", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "runtimes", "abc1234.replace.tmp")
		if err := os.MkdirAll(backup, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backup, "manifest.json"), []byte(`{"commit":"abc1234"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		st := Open(dir, "v0.2.16")
		if st.ReadOnly {
			t.Fatalf("expected writable root, got read-only (%s: %s)", st.Reason, st.Detail)
		}
		if _, err := os.Stat(filepath.Join(dir, "runtimes", "abc1234", "manifest.json")); err != nil {
			t.Fatalf("expected backup restored by Open: %v", err)
		}
		if _, err := os.Lstat(backup); !os.IsNotExist(err) {
			t.Fatalf("backup remained after Open: %v", err)
		}
	})

	t.Run("newer_readonly_root_is_never_modified", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, datamigrate.StampFile), []byte(`{"data_version":999,"app_version":"v9.9.9"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		backup := filepath.Join(dir, "runtimes", "abc1234.replace.tmp")
		if err := os.MkdirAll(backup, 0o755); err != nil {
			t.Fatal(err)
		}

		st := Open(dir, "v0.2.16")
		if !st.ReadOnly || st.Reason != ReasonNewer {
			t.Fatalf("expected read-only newer root, got %+v", st)
		}
		if _, err := os.Lstat(backup); err != nil {
			t.Fatalf("read-only Open touched runtime backup: %v", err)
		}
	})
}
