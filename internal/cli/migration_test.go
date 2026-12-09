package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestStartDuringDataRootMigration(t *testing.T) {
	if os.Getenv("REIMS_TEST_MIGRATION_CLI") == "1" {
		for _, args := range [][]string{{"vm", "start", "guest"}, {"vm", "resume", "guest"}, {"vm", "create", "guest"}, {"plugin", "install", "sample"}} {
			_, err := run(args)
			var coded *i18n.CodedError
			if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_MIGRATING" {
				t.Fatalf("%v during migration: %v", args, err)
			}
		}
		return
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	release, err := config.LockForMigration(i18n.EnUS)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStartDuringDataRootMigration$")
	cmd.Env = append(os.Environ(), "REIMS_TEST_MIGRATION_CLI=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("CLI: %v\n%s", err, out)
	}
}

func TestExplicitDataRootDuringMove(t *testing.T) {
	source, target, other := t.TempDir(), t.TempDir(), t.TempDir()
	// The CLI cannot create a lock beside this location pointer.
	blocker := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(blocker, "location.json"))
	release, err := datamigrate.LockFolders(source, target, errors.New("folder busy"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	protected := []string{source, target, source + string(filepath.Separator) + "."}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(source, alias); err == nil {
		protected = append(protected, alias)
	}
	for _, dir := range protected {
		_, err := run([]string{"--data-root", dir, "vm", "start", "guest"})
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_MIGRATING" {
			t.Errorf("start from %s during move: %v", dir, err)
		}
		if _, err := run([]string{"--data-root", dir, "version"}); err != nil {
			t.Errorf("version during move: %v", err)
		}
		if datamigrate.HasStamp(dir) {
			t.Fatalf("CLI upgraded locked folder: %s", dir)
		}
	}
	if _, err := run([]string{"--data-root", other, "runtime", "list"}); err != nil || !datamigrate.HasStamp(other) {
		t.Fatalf("independent folder: %v", err)
	}
}

// The migration gate uses this same driver inventory on a fresh installation.
func TestInitializedEmptyLibraryWithoutRuntime(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	cfg := &config.Config{DataRoot: t.TempDir()}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeService()
	vms, err := svc.List(t.Context())
	if err != nil || len(vms) != 0 {
		t.Fatalf("fresh installation: vms=%+v, err=%v", vms, err)
	}
}
