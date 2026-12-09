package dataroot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/filelock"
)

func writeStamp(t *testing.T, dir string, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, datamigrate.StampFile), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

// snapshot lists every entry under dir with its size and modification time,
// to prove a read-only open created or changed nothing.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil {
			out[p] = fmt.Sprintf("%s/%d", info.ModTime(), info.Size())
		}
		return nil
	})
	return out
}

func assertUntouched(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after := snapshot(t, dir)
	if len(after) != len(before) {
		t.Fatalf("entries changed: before %d, after %d (%v)", len(before), len(after), after)
	}
	for p, v := range before {
		if after[p] != v {
			t.Fatalf("%s changed", p)
		}
	}
}

func TestNewerFolderOpensReadOnlyAndUntouched(t *testing.T) {
	dir := t.TempDir()
	writeStamp(t, dir, `{"data_version": 999}`)
	before := snapshot(t, dir)

	st := Open(dir, "0.2.12")
	if !st.ReadOnly || st.Reason != ReasonNewer || st.Version != 999 {
		t.Fatalf("Open = %+v, want read-only newer v999", st)
	}
	assertUntouched(t, dir, before)
	explicit, release, err := OpenForUse(dir, "0.2.12", "en-US")
	if err != nil || release != nil || explicit.Reason != ReasonNewer {
		t.Fatalf("explicit newer layout: %+v, %v", explicit, err)
	}
	assertUntouched(t, dir, before)
}

func TestOpenForUsePinsUpgradedFolder(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	st, release, err := OpenForUse(source, "0.2.12", "en-US")
	if err != nil || st.ReadOnly || len(st.Migrated) == 0 {
		t.Fatalf("open explicit legacy folder: %+v, %v", st, err)
	}
	defer release()
	// A plugin starting a VM within this command can enter the same folder.
	_, nested, err := OpenForUse(source, "0.2.12", "en-US")
	if err != nil {
		t.Fatal(err)
	}
	nested()
	busy := errors.New("CLI is using the folder")
	if unlock, err := datamigrate.LockFolders(source, target, busy); !errors.Is(err, busy) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("move during explicit CLI operation: %v", err)
	}
}

func TestDamagedStampOpensReadOnlyUntilRepaired(t *testing.T) {
	dir := t.TempDir()
	writeStamp(t, dir, `{not json`)
	before := snapshot(t, dir)

	st := Open(dir, "0.2.12")
	if !st.ReadOnly || st.Reason != ReasonDamaged {
		t.Fatalf("Open = %+v, want read-only damaged", st)
	}
	assertUntouched(t, dir, before)

	st = Repair(dir, "0.2.12")
	if st.ReadOnly || st.Version != datamigrate.CurrentVersion {
		t.Fatalf("Repair = %+v, want writable at v%d", st, datamigrate.CurrentVersion)
	}
	if again := Open(dir, "0.2.12"); again.ReadOnly || len(again.Migrated) != 0 {
		t.Fatalf("Open after repair = %+v, want writable with nothing to migrate", again)
	}
}

func TestUnstampedFolderMigratesOnce(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir, "0.2.12")
	if st.ReadOnly || st.Version != datamigrate.CurrentVersion {
		t.Fatalf("Open = %+v, want writable at v%d", st, datamigrate.CurrentVersion)
	}
	raw, err := os.ReadFile(filepath.Join(dir, datamigrate.StampFile))
	if err != nil {
		t.Fatal(err)
	}
	var stamp datamigrate.Stamp
	if json.Unmarshal(raw, &stamp) != nil || stamp.WrittenBy != "0.2.12" {
		t.Fatalf("stamp = %s", raw)
	}

	// An up-to-date folder needs no lock, so opening it creates nothing.
	if err := os.Remove(filepath.Join(dir, LockFile)); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	if st := Open(dir, "0.2.12"); st.ReadOnly {
		t.Fatalf("second Open = %+v", st)
	}
	assertUntouched(t, dir, before)
}

func TestMissingFolderIsWritable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-yet")
	if st := Open(dir, "0.2.12"); st.ReadOnly {
		t.Fatalf("Open = %+v, want writable", st)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("Open created the folder")
	}
}

// Two processes opening one unmigrated folder at once: the lock and the
// second stamp read under it mean the steps run exactly once.
func TestConcurrentOpensMigrateOnce(t *testing.T) {
	dir := t.TempDir()
	const n = 4
	var wg sync.WaitGroup
	results := make([]Status, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = Open(dir, "0.2.12")
		}(i)
	}
	wg.Wait()
	ran := 0
	for _, st := range results {
		if st.ReadOnly {
			t.Fatalf("Open = %+v", st)
		}
		if len(st.Migrated) > 0 {
			ran++
		}
	}
	if ran != 1 {
		t.Fatalf("migration ran %d times, want 1", ran)
	}
}

func TestHeldLockOpensReadOnlyBusy(t *testing.T) {
	dir := t.TempDir()
	release, err := filelock.Acquire(context.Background(), filepath.Join(dir, LockFile), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	old := lockWait
	lockWait = 200 * time.Millisecond
	defer func() { lockWait = old }()

	if st := Open(dir, "0.2.12"); !st.ReadOnly || st.Reason != ReasonBusy {
		t.Fatalf("Open = %+v, want read-only busy", st)
	}
}
