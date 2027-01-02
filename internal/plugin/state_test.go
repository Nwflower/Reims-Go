package plugin

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Nwflower/reims-go/internal/filelock"
)

func bootManager(t *testing.T, opts ManagerOptions) *Manager {
	t.Helper()
	mgr, err := NewManager(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	return mgr
}

func startBoot(t *testing.T, mgr *Manager) string {
	t.Helper()
	if err := mgr.LoadExternal(); err != nil {
		t.Fatal(err)
	}
	if mgr.bootFile == nil {
		t.Fatal("no startup marker")
	}
	return mgr.bootFile.Name()
}

// Simulate process death without any successful shutdown path.
func crashBoot(t *testing.T, mgr *Manager) {
	t.Helper()
	filelock.Unlock(mgr.bootFile)
	if err := mgr.bootFile.Close(); err != nil {
		t.Fatal(err)
	}
	mgr.bootFile = nil
}

func requireAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker %s should be gone, stat error: %v", path, err)
	}
}

func TestBootInterleavedCrash(t *testing.T) {
	for _, finish := range []string{"cancel", "complete"} {
		t.Run(finish, func(t *testing.T) {
			opts := ManagerOptions{DataRoot: t.TempDir()}
			desktop := bootManager(t, opts)
			a := startBoot(t, desktop)
			cli := bootManager(t, opts)
			b := startBoot(t, cli)
			if a == b || cli.CrashDetected() || DidLastStartupCrash(cli.layout.Root) {
				t.Fatal("overlapping live boots must have independent, locked markers")
			}
			crashBoot(t, cli)
			if finish == "cancel" {
				desktop.CancelBoot()
			} else {
				desktop.MarkBootComplete()
			}
			requireAbsent(t, a)
			if raw, err := os.ReadFile(b); err != nil || string(raw) != "booting\n" {
				t.Fatalf("lost CLI crash: %q, %v", raw, err)
			}
			next := bootManager(t, opts)
			if !next.CrashDetected() {
				t.Fatal("next manager missed CLI crash")
			}
			startBoot(t, next)
			next.MarkBootComplete()
			requireAbsent(t, b)
		})
	}
}

func TestBootCompletionDoesNotRetireLivePeer(t *testing.T) {
	opts := ManagerOptions{DataRoot: t.TempDir()}
	desktop := bootManager(t, opts)
	a := startBoot(t, desktop)
	cli := bootManager(t, opts)
	if cli.CrashDetected() {
		t.Fatal("live desktop reported as crashed")
	}
	b := startBoot(t, cli)
	cli.MarkBootComplete()
	requireAbsent(t, b)
	if _, err := os.Stat(a); err != nil {
		t.Fatal(err)
	}
	crashBoot(t, desktop)
	if !bootManager(t, opts).CrashDetected() {
		t.Fatal("missed desktop crash after CLI completed")
	}
}

func TestBootConcurrentScannersSeeCrash(t *testing.T) {
	opts := ManagerOptions{DataRoot: t.TempDir()}
	writer := bootManager(t, opts)
	path := startBoot(t, writer)
	crashBoot(t, writer)
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if ok, err := filelock.TrySharedLock(reader); err != nil || !ok {
		t.Fatalf("first scanner could not lock crash marker: %v", err)
	}
	defer filelock.Unlock(reader)
	if !bootManager(t, opts).CrashDetected() {
		t.Error("manager missed a crash while another scanner held a shared lock")
	}
	if !DidLastStartupCrash(writer.layout.Root) {
		t.Error("standalone scan missed a crash while another scanner held a shared lock")
	}
}

func TestBootRecoveryRechecksOwnership(t *testing.T) {
	opts := ManagerOptions{DataRoot: t.TempDir()}
	writer := bootManager(t, opts)
	path := startBoot(t, writer)
	crashBoot(t, writer)
	recovery := bootManager(t, opts)
	if !recovery.CrashDetected() {
		t.Fatal("expected crash")
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if ok, err := filelock.TryLock(f); err != nil || !ok {
		t.Fatalf("could not lock marker: %v", err)
	}
	defer filelock.Unlock(f)
	startBoot(t, recovery)
	recovery.MarkBootComplete()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("recovery removed a locked marker", err)
	}
}

func TestBootLegacyAndSafeMode(t *testing.T) {
	opts := ManagerOptions{DataRoot: t.TempDir()}
	writer := bootManager(t, opts)
	path := startBoot(t, writer)
	crashBoot(t, writer)
	safe := ManagerOptions{DataRoot: opts.DataRoot, SafeMode: true}
	for _, name := range []string{StartupSentinel, ".startup-init"} {
		legacy := filepath.Join(writer.layout.Root, name)
		if err := os.WriteFile(legacy, []byte("2026-01-01T00:00:00Z\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mgr := bootManager(t, safe)
		if !mgr.CrashDetected() || len(mgr.observedCrashPaths) != 2 {
			t.Fatal("missed legacy crash")
		}
		if err := mgr.LoadExternal(); err != nil || mgr.bootFile != nil {
			t.Fatalf("safe-mode startup wrote a marker: %v", err)
		}
		mgr.CancelBoot()
		if _, err := os.Stat(legacy); err != nil {
			t.Fatal(err)
		}
		bootManager(t, safe).MarkBootComplete()
		requireAbsent(t, legacy)
		if _, err := os.Stat(path); err != nil {
			t.Fatal("safe mode removed peer crash", err)
		}
	}
}

func TestBootRecoveryPreservesReplacedLegacyMarkers(t *testing.T) {
	for _, safe := range []bool{false, true} {
		opts := ManagerOptions{DataRoot: t.TempDir(), SafeMode: safe}
		dir := NewPluginsLayout(opts.DataRoot).Root
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{StartupSentinel, ".startup-init"} {
			path := filepath.Join(dir, name)
			const previous = "2026-01-01T00:00:00Z\n"
			const replacement = "2026-01-01T00:00:01Z\n"
			if err := os.WriteFile(path, []byte(previous), 0o600); err != nil {
				t.Fatal(err)
			}
			mgr := bootManager(t, opts)
			if !mgr.CrashDetected() {
				t.Fatalf("missed %s before replacement (safe=%v)", name, safe)
			}
			if err := mgr.LoadExternal(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(replacement), 0o600); err != nil {
				t.Fatal(err)
			}
			mgr.MarkBootComplete()
			if got, err := os.ReadFile(path); err != nil || string(got) != replacement {
				t.Fatalf("replacement %s changed (safe=%v): %q, %v", name, safe, got, err)
			}
			bootManager(t, opts).MarkBootComplete()
			requireAbsent(t, path)
		}
	}
}

func TestBootCompletionVisibleBeforeUnlink(t *testing.T) {
	for _, finish := range []string{"cancel", "complete"} {
		t.Run(finish, func(t *testing.T) {
			opts := ManagerOptions{DataRoot: t.TempDir()}
			mgr := bootManager(t, opts)
			path := startBoot(t, mgr)
			// This handle keeps the file alive even while the owner tries to delete it.
			peer, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			if finish == "cancel" {
				mgr.CancelBoot()
			} else {
				mgr.MarkBootComplete()
			}
			var raw [16]byte
			n, err := peer.Read(raw[:])
			if err != nil || string(raw[:n]) != "done\n" || DidLastStartupCrash(mgr.layout.Root) {
				t.Fatalf("unexpected completion state: %q, %v", raw[:n], err)
			}
			peer.Close()
			if bootManager(t, opts).CrashDetected() {
				t.Fatal("delayed deletion reported as a crash")
			}
			requireAbsent(t, path)
		})
	}
}

func TestBootDoneAndUnpublishedMarkers(t *testing.T) {
	dir := t.TempDir()
	opts := ManagerOptions{DataRoot: dir}
	root := NewPluginsLayout(dir).Root
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base := SentinelPath(root)
	for suffix, content := range map[string]string{".done": "done\n", ".creating": "", ".lock": "legacy lock"} {
		if err := os.WriteFile(base+suffix, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if DidLastStartupCrash(root) || bootManager(t, ManagerOptions{DataRoot: dir, ReadOnly: true}).CrashDetected() {
		t.Fatal("false crash during read-only scan")
	}
	if _, err := os.Stat(base + ".done"); err != nil {
		t.Fatal("read-only query removed a marker", err)
	}
	if bootManager(t, opts).CrashDetected() {
		t.Fatal("completed or unpublished marker reported as a crash")
	}
	requireAbsent(t, base+".done")
}

func TestBootConcurrentManagers(t *testing.T) {
	opts := ManagerOptions{DataRoot: t.TempDir()}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			mgr, err := NewManager(opts)
			if err != nil {
				t.Error(err)
				return
			}
			defer mgr.Close()
			if err := mgr.LoadExternal(); err != nil || mgr.bootFile == nil || mgr.CrashDetected() {
				t.Errorf("concurrent boot: err=%v, marker=%v, crash=%v", err, mgr.bootFile, mgr.CrashDetected())
			}
			if i%2 == 0 {
				mgr.CancelBoot()
			} else {
				mgr.MarkBootComplete()
			}
		})
	}
	wg.Wait()
	if bootManager(t, opts).CrashDetected() {
		t.Fatal("clean concurrent startups left a crash")
	}
}

func TestStateStorePersistsSettingsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	store := NewStateStore(dir)
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	const id = "test.settings"
	state.Plugins[id] = &PluginRecord{ID: id, Enabled: true, AppSettings: map[string]any{"enabled": true}}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	state.Plugins[id].Enabled = false
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	state, err = NewStateStore(dir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if rec := state.Plugins[id]; rec == nil || rec.Enabled || rec.AppSettings["enabled"] != true {
		t.Fatalf("reopened plugin = %+v", rec)
	}
	backup, err := os.ReadFile(store.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	restoreDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(restoreDir, StateFileName), backup, 0o600); err != nil {
		t.Fatal(err)
	}
	previous, err := NewStateStore(restoreDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if rec := previous.Plugins[id]; rec == nil || !rec.Enabled {
		t.Fatalf("backup plugin = %+v", rec)
	}
}

func TestStateStoreReportsCorruption(t *testing.T) {
	store := NewStateStore(t.TempDir())
	if err := os.WriteFile(store.Path(), []byte(`{"plugins":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err := store.Load(); err == nil || state != nil {
		t.Fatalf("corrupt JSON loaded as %+v, error: %v", state, err)
	}
}

func TestLegacyPluginChoicesSurviveSave(t *testing.T) {
	store := NewStateStore(t.TempDir())
	legacy := `{"schema":1,"plugins":{
		"test.on":{"id":"test.on","enabled":true,"pinned":true,"approved_entry_hash":"abc"},
		"test.off":{"id":"test.off","enabled":false,"blocking_guard_ok":true,"app_settings":{"key":"value"}}
	}}`
	if err := os.WriteFile(store.Path(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if on := saved.Plugins["test.on"]; on == nil || !on.Enabled || on.ApprovedEntryHash != "abc" {
		t.Fatalf("lost enabled plugin or approval: %+v", on)
	}
	if off := saved.Plugins["test.off"]; off == nil || off.Enabled || off.AppSettings["key"] != "value" {
		t.Fatalf("lost disabled plugin or settings: %+v", off)
	}
}
