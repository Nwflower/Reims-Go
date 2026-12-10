package dataroot

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/filelock"
	rt "github.com/Nwflower/reims-go/internal/runtime"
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
	writeRuntimeBackup(t, dir)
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

func TestOpenRecoversRuntimeAtRenameBoundaries(t *testing.T) {
	const id = "1234abc"
	for _, kind := range []string{rt.DefaultKind, "plugin-demo"} {
		for _, boundary := range []string{"before-first", "after-first", "after-second", "after-cleanup"} {
			t.Run(kind+"/"+boundary, func(t *testing.T) {
				cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: id}
				parent := cfg.RuntimesDir()
				if kind != rt.DefaultKind {
					parent = filepath.Join(parent, kind)
					cfg.ActiveRuntime = kind + "/" + id
				}
				if st := Open(cfg.DataRoot, "1.0.0"); st.ReadOnly {
					t.Fatal(st)
				}
				if err := config.Save("", &cfg); err != nil {
					t.Fatal(err)
				}
				final := filepath.Join(parent, id)
				backup := final + ".replace.tmp"
				staged := filepath.Join(cfg.RuntimesDir(), "install-123.tmp", "bundle")
				write := func(dir, commit, generation string) {
					t.Helper()
					data, err := json.Marshal(rt.Manifest{Kind: kind, Commit: commit, BuiltAt: generation})
					if err != nil {
						t.Fatal(err)
					}
					for rel, body := range map[string]string{
						"manifest.json": string(data), "bin/reims-ctl.exe": generation,
						"qemu/bin/qemu-system-x86_64.exe": generation,
					} {
						path := filepath.Join(dir, filepath.FromSlash(rel))
						if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte(body), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				write(final, id, "old")
				write(staged, id, "new")
				unrelated := filepath.Join(parent, "stray.replace.tmp")
				write(unrelated, "different", "keep")
				if boundary != "before-first" {
					if err := os.Rename(final, backup); err != nil {
						t.Fatal(err)
					}
				}
				want := "old"
				if boundary == "after-second" || boundary == "after-cleanup" {
					if err := os.Rename(staged, final); err != nil {
						t.Fatal(err)
					}
					want = "new"
				}
				if boundary == "after-cleanup" {
					if err := os.RemoveAll(backup); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					if st := Open(cfg.DataRoot, "1.0.0"); st.ReadOnly {
						t.Fatal(st)
					}
					current, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
					if err != nil || current.ActiveRuntime != cfg.ActiveRuntime {
						t.Fatalf("saved selection = %+v, %v", current, err)
					}
					list, err := rt.List(current)
					if err != nil || len(list) != 1 || list[0].Dir != final || !list[0].Active {
						t.Fatalf("inventory = %+v, %v", list, err)
					}
					active, err := rt.ResolveForKind(current, kind)
					if err != nil || active.Dir != final || active.Manifest.BuiltAt != want {
						t.Fatalf("active = %+v, %v; want generation %s", active, err, want)
					}
					for _, rel := range []string{"bin/reims-ctl.exe", "qemu/bin/qemu-system-x86_64.exe"} {
						data, err := os.ReadFile(filepath.Join(final, filepath.FromSlash(rel)))
						if err != nil || string(data) != want {
							t.Fatalf("%s = %q, %v; want %s", rel, data, err, want)
						}
					}
					if _, err := os.Lstat(backup); !os.IsNotExist(err) {
						t.Fatalf("backup after discovery: %v", err)
					}
					if _, err := os.Stat(filepath.Join(unrelated, "manifest.json")); err != nil {
						t.Fatal(err)
					}
					if want == "old" {
						if _, err := os.Stat(filepath.Join(staged, "manifest.json")); err != nil {
							t.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func TestRecoverRuntimeDuringMigrationAndExplicitOpen(t *testing.T) {
	for _, entry := range []string{"migration", "explicit", "move"} {
		t.Run(entry, func(t *testing.T) {
			dir := t.TempDir()
			if entry != "migration" {
				if st := Open(dir, "1.0.0"); st.ReadOnly {
					t.Fatal(st)
				}
			}
			final := writeRuntimeBackup(t, dir)
			var st Status
			switch entry {
			case "migration":
				st = Open(dir, "1.0.0")
				if len(st.Migrated) == 0 {
					t.Fatal("folder was not migrated")
				}
			case "explicit":
				status, release, err := OpenForUse(dir, "1.0.0", "en-US")
				if err != nil || release == nil {
					t.Fatalf("explicit open = %+v, %v", status, err)
				}
				defer release()
				st = status
			case "move":
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				release, err := config.LockDataFolder(root, true, config.MigrationBusy("en-US"))
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				st = OpenLocked(dir, "1.0.0")
			}
			if st.ReadOnly {
				t.Fatal(st)
			}
			if _, err := os.Stat(filepath.Join(final, "manifest.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOpenRecoversAndInstallsWithRuntimeRootJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows junctions")
	}
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "candidate"}
	target := t.TempDir()
	final := writeRuntimeBackup(t, target)
	if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", cfg.RuntimesDir(), filepath.Dir(final)).CombinedOutput(); err != nil {
		t.Fatalf("create runtime root junction: %v (%s)", err, out)
	}
	if st := Open(cfg.DataRoot, "1.0.0"); st.ReadOnly {
		t.Fatal(st)
	}
	backup := final + ".replace.tmp"
	if err := os.Rename(final, backup); err != nil {
		t.Fatalf("recovery did not restore the runtime through its junction: %v", err)
	}
	if err := rt.RecoverReplacements(cfg.RuntimesDir()); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "candidate.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for name, body := range map[string]string{
		"manifest.json":                   `{"commit":"candidate"}`,
		"bin/reims-ctl.exe":               "updated control",
		"qemu/bin/qemu-system-x86_64.exe": "updated qemu",
	} {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(entry, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	installed, err := rt.InstallFromArchive(&cfg, archive, nil)
	if err != nil || installed.Dir != filepath.Join(cfg.RuntimesDir(), "candidate") {
		t.Fatalf("install through runtime root junction = %+v, %v", installed, err)
	}
	if data, err := os.ReadFile(filepath.Join(final, "bin", "reims-ctl.exe")); err != nil || string(data) != "updated control" {
		t.Fatalf("updated executable in the resolved root = %q, %v", data, err)
	}
	if st := Open(cfg.DataRoot, "1.0.0"); st.ReadOnly {
		t.Fatal(st)
	}
	if active, err := rt.ResolveActive(&cfg); err != nil || active.Dir != installed.Dir || !active.Active {
		t.Fatalf("active runtime through its junction = %+v, %v", active, err)
	}
}

func TestOpenReportsRuntimeRecoveryLockError(t *testing.T) {
	dir := t.TempDir()
	if st := Open(dir, "1.0.0"); st.ReadOnly {
		t.Fatal(st)
	}
	final := writeRuntimeBackup(t, dir)
	if err := os.Mkdir(filepath.Join(filepath.Dir(final), ".reims-go-runtime.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	st := Open(dir, "1.0.0")
	if !st.ReadOnly || st.Reason != ReasonMigrationFailed || st.Detail == "" {
		t.Fatalf("open = %+v, want runtime lock failure", st)
	}
	assertUntouched(t, dir, before)
}

func writeRuntimeBackup(t *testing.T, dir string) string {
	t.Helper()
	final := filepath.Join(dir, "runtimes", "candidate")
	backup := final + ".replace.tmp"
	if err := os.MkdirAll(backup, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "manifest.json"), []byte(`{"commit":"candidate"}`), 0600); err != nil {
		t.Fatal(err)
	}
	return final
}
