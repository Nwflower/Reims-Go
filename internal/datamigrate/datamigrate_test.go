package datamigrate

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func mkVM(t *testing.T, dataRoot, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(VMRoot(dataRoot), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func marker(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, driver.OwnerMarkerFile))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func TestRunStampsAndMarksLegacyVMs(t *testing.T) {
	root := t.TempDir()
	legacy := mkVM(t, root, "macos-tahoe", map[string]string{"vm.toml": "name = 'x'"})
	sidecar := mkVM(t, root, "linux-box", map[string]string{"vm.toml": "", driver.OwnerMarkerFile: "community.driver.linux\n"})
	junk := mkVM(t, root, "half-created", nil)

	res, err := Run(root, "0.2.12")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.From != 0 || res.To != CurrentVersion || !reflect.DeepEqual(res.Applied, []string{"vm-owner-markers", "guest-vmref-metadata", "clipboard-plugin-settings"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := marker(t, legacy); got != driver.BuiltinReimsMacOSDriverID {
		t.Fatalf("legacy VM marker = %q", got)
	}
	if got := marker(t, sidecar); got != "community.driver.linux" {
		t.Fatalf("sidecar marker overwritten: %q", got)
	}
	if got := marker(t, junk); got != "" {
		t.Fatalf("folder without vm.toml got a marker: %q", got)
	}
	st, err := ReadStamp(root)
	if err != nil || st.DataVersion != CurrentVersion || st.WrittenBy != "0.2.12" {
		t.Fatalf("stamp = %+v, err %v", st, err)
	}

	// Second start: already current, nothing rewritten.
	before, _ := os.ReadFile(filepath.Join(root, StampFile))
	res, err = Run(root, "0.2.13")
	if err != nil || len(res.Applied) != 0 || res.From != CurrentVersion {
		t.Fatalf("second Run = %+v, %v", res, err)
	}
	after, _ := os.ReadFile(filepath.Join(root, StampFile))
	if string(before) != string(after) {
		t.Fatalf("stamp rewritten on a no-op start")
	}
}

func TestRunLeavesNewerLayoutAlone(t *testing.T) {
	root := t.TempDir()
	legacy := mkVM(t, root, "old", map[string]string{"vm.toml": ""})
	if err := writeStamp(root, Stamp{DataVersion: CurrentVersion + 5, WrittenBy: "9.0.0"}); err != nil {
		t.Fatal(err)
	}
	res, err := Run(root, "0.2.12")
	if err != nil || !res.Newer || len(res.Applied) != 0 {
		t.Fatalf("Run on newer layout = %+v, %v", res, err)
	}
	if got := marker(t, legacy); got != "" {
		t.Fatalf("migrated a newer layout: marker %q", got)
	}
	if st, _ := ReadStamp(root); st.DataVersion != CurrentVersion+5 || st.WrittenBy != "9.0.0" {
		t.Fatalf("newer stamp changed: %+v", st)
	}
}

// A damaged stamp may come from a newer release, so Run leaves the folder
// alone; Repair, on the user's request, rebuilds it from version 0.
func TestDamagedStampNeedsExplicitRepair(t *testing.T) {
	root := t.TempDir()
	stampPath := filepath.Join(root, StampFile)
	if err := os.WriteFile(stampPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(root, "0.2.12"); !errors.Is(err, ErrDamagedStamp) {
		t.Fatalf("Run on a damaged stamp: err = %v, want ErrDamagedStamp", err)
	}
	if raw, _ := os.ReadFile(stampPath); string(raw) != "{not json" {
		t.Fatalf("Run rewrote a damaged stamp: %q", raw)
	}
	if _, err := Repair(root, "0.2.12"); err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if st, err := ReadStamp(root); err != nil || st.DataVersion != CurrentVersion {
		t.Fatalf("stamp after repair = %+v, %v", st, err)
	}
}

func TestRunStopsAtFailedStep(t *testing.T) {
	root := t.TempDir()
	var ran []string
	ok := func(name string) func(string) error {
		return func(string) error { ran = append(ran, name); return nil }
	}
	steps := []Step{
		{To: 1, Name: "one", Run: ok("one")},
		{To: 2, Name: "two", Run: func(string) error { return errors.New("disk full") }},
		{To: 3, Name: "three", Run: ok("three")},
	}
	now := func() time.Time { return time.Unix(0, 0) }
	res, err := run(root, "1.0.0", steps, 3, now, false)
	if err == nil || !strings.Contains(err.Error(), `"two"`) {
		t.Fatalf("expected failure in step two, got %v", err)
	}
	if res.To != 1 || !reflect.DeepEqual(ran, []string{"one"}) {
		t.Fatalf("result %+v, ran %v", res, ran)
	}
	if st, _ := ReadStamp(root); st.DataVersion != 1 {
		t.Fatalf("stamp should hold the last good layout, got %+v", st)
	}

	// Next start resumes from layout 1 once the problem is gone.
	steps[1].Run = ok("two")
	ran = nil
	res, err = run(root, "1.0.0", steps, 3, now, false)
	if err != nil || res.From != 1 || res.To != 3 || !reflect.DeepEqual(ran, []string{"two", "three"}) {
		t.Fatalf("resume = %+v, ran %v, err %v", res, ran, err)
	}
}

func TestRunWithoutDataFolderIsNoop(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-created-yet")
	if res, err := Run(missing, "0.2.12"); err != nil || !reflect.DeepEqual(res, Result{}) {
		t.Fatalf("Run on missing folder = %+v, %v", res, err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Run created the data folder")
	}
	if res, err := Run("", "0.2.12"); err != nil || !reflect.DeepEqual(res, Result{}) {
		t.Fatalf("Run with empty root = %+v, %v", res, err)
	}
}
