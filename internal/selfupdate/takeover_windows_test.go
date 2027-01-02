//go:build windows

package selfupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"golang.org/x/sys/windows"
)

func TestTakeoverUsesCoreIdentityAndWaitsForExit(t *testing.T) {
	if root := os.Getenv("REIMS_TEST_TAKEOVER_CORE"); root != "" {
		lock, err := corectl.AcquireInstanceLock(corectl.DefaultInstanceID)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		quit := make(chan struct{})
		err = lock.Start(corectl.Options{AppVersion: "v1.0.0", DataRoot: func() string { return root },
			Resume:       func() {},
			NativeActive: func() bool { return false }, Drain: func(context.Context) error { return nil }, Quit: func() { close(quit) },
		})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("listening")
		<-quit
		return
	}
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTakeoverUsesCoreIdentityAndWaitsForExit$")
	cmd.Env = append(os.Environ(), "REIMS_TEST_TAKEOVER_CORE="+root)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || scanner.Text() != "listening" {
		t.Fatalf("startup: %s %v", scanner.Text(), scanner.Err())
	}
	core, pid, err := discoverClient(123)
	if err != nil || core == nil || int(pid) != cmd.Process.Pid {
		t.Fatalf("Core discovery %d, %v", pid, err)
	}
	defer core.Close()
	guard, err := admitTakeover(core, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.close()
	if _, err := config.AcquireVMMutation(root, "competitor"); !errors.Is(err, config.ErrVMAdmissionFrozen) {
		t.Fatal(err)
	}
	legacy := func() error { t.Fatal("tray invoked"); return nil }
	store := journal.NewStore(root)
	if err := store.Save(&journal.SessionJournal{State: journal.StateActiveGuest}); err != nil {
		t.Fatal(err)
	}
	if err := requestExit(core, legacy); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("WAL bypass", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := requestExit(core, legacy); err != nil {
		t.Fatal(err)
	}
	if alive, err := core.Info.Alive(); err != nil || alive {
		t.Fatalf("exit not confirmed %v %v", alive, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyTakeoverFallbackAndFinalWALGuard(t *testing.T) {
	if os.Getenv("REIMS_LEGACY_CHILD") == "1" {
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return
	}
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("REIMS_GO_DATA_ROOT", t.TempDir())
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	if _, err := admitTakeover(nil, windows.CurrentProcess()); err == nil {
		t.Fatal("missing explicit pointer accepted")
	}
	if _, err := admitTakeover(nil, 0); err == nil {
		t.Fatal("unreadable command line accepted")
	}
	if err := config.SaveLocation(root); err != nil {
		t.Fatal(err)
	}
	oldLocation := config.LocationPath()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLegacyTakeoverFallbackAndFinalWALGuard$", "--", "--data-root="+root)
	cmd.Env = append(os.Environ(), "REIMS_LEGACY_CHILD=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			in.Close()
			cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("legacy fixture: %q %v", line, err)
	}
	migrate, err := config.LockForMigration("en-US")
	if err != nil {
		t.Fatal(err)
	}
	updaterLocation := filepath.Join(t.TempDir(), "different.json")
	t.Setenv("REIMS_GO_LOCATION_FILE", updaterLocation)
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(cmd.Process.Pid))
	if err != nil {
		migrate()
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	blocked, err := admitTakeover(nil, process)
	migrate()
	if err == nil {
		blocked.close()
		t.Fatal("custom legacy location migration bypassed")
	}
	if _, err := os.Stat(filepath.Join(root, ".vm-admission.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("admitted a VM root before locking the custom location", err)
	}
	core, pid, err := discoverClient(456)
	if err != nil || core != nil || pid != 456 {
		t.Fatalf("legacy PID %d %v", pid, err)
	}
	tray := errors.New("tray")
	if err := requestExit(core, func() error { return tray }); !errors.Is(err, tray) {
		t.Fatal("legacy exit not requested")
	}
	store := journal.NewStore(root)
	session, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	if _, err := admitTakeover(nil, process); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("session bypass", err)
	}
	session.Release()
	if err := store.Save(&journal.SessionJournal{State: journal.StateOverlayUp}); err != nil {
		t.Fatal(err)
	}
	if _, err := admitTakeover(nil, process); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("legacy root WAL bypass", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	switched := t.TempDir()
	publish := func(path string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"data_root": path})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oldLocation, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish("relative")
	if _, err := admitTakeover(nil, process); err == nil {
		t.Fatal("relative pointer accepted")
	}
	publish(switched)
	store = journal.NewStore(switched)
	recovery, err := store.TryAcquireRecoveryLock()
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Release()
	if _, err := admitTakeover(nil, process); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("switched recovery bypass", err)
	}
	recovery.Release()
	if err := store.Save(&journal.SessionJournal{State: journal.StateActiveGuest}); err != nil {
		t.Fatal(err)
	}
	if _, err := admitTakeover(nil, process); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("switched WAL bypass", err)
	}
	publish(root)
	guard, err := admitTakeover(nil, process)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.close()
	if len(guard.unlocks) != 2 {
		t.Fatal("expected locks for both location files")
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", oldLocation)
	if unlock, err := config.LockForMigration("en-US"); err == nil {
		unlock()
		t.Fatal("released the legacy location lock before replacement")
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", updaterLocation)
	publish(switched)
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	old, newFile := filepath.Join(root, "old"), filepath.Join(root, "new")
	for _, path := range []string{old, newFile} {
		if err := os.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(&journal.SessionJournal{State: journal.StateRestoreHost}); err != nil {
		t.Fatal(err)
	}
	if err := guard.replace(newFile, old); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("late WAL bypass", err)
	}
	if raw, err := os.ReadFile(old); err != nil || string(raw) != old {
		t.Fatal("old file changed", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	session, err = store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	if err := guard.replace(newFile, old); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("late session bypass", err)
	}
	session.Release()
	if err := guard.replace(newFile, old); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(old); err != nil || string(raw) != newFile {
		t.Fatal("replacement failed", err)
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", oldLocation)
	if unlock, err := config.LockForMigration("en-US"); err == nil {
		unlock()
		t.Fatal("released the legacy location lock before possible rollback")
	}
	if err := guard.close(); err != nil {
		t.Fatal(err)
	}
	unlock, err := config.LockForMigration("en-US")
	if err != nil {
		t.Fatal("legacy location lock leaked", err)
	}
	unlock()
}

func TestLaunchRoot(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"--data-root"}, {"--data-root=relative"}, {"--data-root="}, {"--data-root=" + root, "--data-root", root}} {
		if _, err := launchRoot(args); err == nil {
			t.Fatal("invalid flags accepted", args)
		}
	}
	if v, err := launchRoot(nil); v != "" || err != nil {
		t.Fatal(v, err)
	}
	if v, err := launchRoot([]string{"--data-root", root}); v != root || err != nil {
		t.Fatal(v, err)
	}
}

func TestLegacyDefaultLocationWithoutLaunchFlag(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("REIMS_GO_LOCATION_FILE", "")
	t.Setenv("REIMS_GO_DATA_ROOT", "")
	root := t.TempDir()
	if err := config.SaveLocation(root); err != nil {
		t.Fatal(err)
	}
	g, err := admitTakeover(nil, windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if len(g.unlocks) != 1 {
		t.Fatal("duplicate shared lock on the same pointer")
	}
	if len(g.roots) != 1 || g.roots[0].path != root {
		t.Fatal("incorrect launch scope", g.roots)
	}
	if err := os.Remove(config.LocationPath()); err != nil {
		t.Fatal(err)
	}
	if err := g.refresh(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disappearing pointer accepted", err)
	}
}

func TestLegacyConfigOverrideWithoutLaunchFlag(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	t.Setenv("REIMS_GO_DATA_ROOT", "")
	a, b, c := t.TempDir(), t.TempDir(), t.TempDir()
	if err := config.SaveLocation(a); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a, "reims-go.json")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	redirect := func(dir string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"data_root": dir})
		if err != nil {
			t.Fatal(err)
		}
		write(path, raw)
	}
	reject := func(want error) {
		t.Helper()
		g, err := admitTakeover(nil, windows.CurrentProcess())
		if err == nil {
			g.close()
			t.Fatal("unsafe configuration admitted")
		}
		if want != nil && !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	reject(nil)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"{", "null", `{"data_root":1}`, `{"data_root":"relative"}`} {
		write(path, []byte(raw))
		reject(nil)
	}
	redirect(b)
	store := journal.NewStore(b)
	session, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	reject(ErrUpdateBlockedByNativeSession)
	session.Release()
	if err := store.Save(&journal.SessionJournal{State: journal.StateActiveGuest}); err != nil {
		t.Fatal(err)
	}
	reject(ErrUpdateBlockedByNativeSession)
	redirect(a)
	g, err := admitTakeover(nil, windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if len(g.roots) != 1 {
		t.Fatal("self-reference was not deduplicated")
	}
	old, next, backup := filepath.Join(a, "old"), filepath.Join(a, "next"), filepath.Join(a, "backup")
	write(old, []byte("old"))
	write(next, []byte("new"))
	write(backup, []byte("backup"))
	// The old desktop saves an override while the updater waits for exit.
	redirect(b)
	if err := g.replace(next, old); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("late config WAL bypass", err)
	}
	if raw, err := os.ReadFile(old); err != nil || string(raw) != "old" {
		t.Fatal("unsafe replacement", err)
	}
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := g.replace(next, old); err != nil {
		t.Fatal(err)
	}
	redirect(c)
	recovery, err := journal.NewStore(c).TryAcquireRecoveryLock()
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Release()
	if err := g.replace(backup, old); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal("rollback ignored new config", err)
	}
	if raw, err := os.ReadFile(old); err != nil || string(raw) != "new" {
		t.Fatal("unsafe rollback", err)
	}
}

func TestTakeoverVersionOrdering(t *testing.T) {
	build := func(stamp string) *debug.BuildInfo {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.time", Value: stamp}}}
	}
	yesterday, today := build("2026-12-03T00:00:00Z"), build("2026-12-04T00:00:00Z")
	for _, tc := range []struct {
		new, old string
		build    *debug.BuildInfo
		want     bool
	}{
		{"v0.2.14", "v0.2.13", today, true},
		{"v0.2.13", "v0.2.13", today, false},
		{"v0.2.12", "v0.2.13", today, false},
		{"v0.2.14-alpha.2", "v0.2.14-alpha.1", today, true},
		{"v0.2.14-alpha.2", "v0.2.14", today, false},
		{"v0.2.14-dev-111aaaa", "v0.2.14-dev-fff3333", today, true},
		{"v0.2.14-dev-fff3333", "v0.2.14-dev-111aaaa", yesterday, false},
		{"v0.2.14-dev-111aaaa", "v0.2.14-dev-fff3333", build(""), false},
	} {
		if got := isNewerClient(tc.new, tc.build, tc.old, yesterday); got != tc.want {
			t.Errorf("take over with %s over %s = %t, want %t", tc.new, tc.old, got, tc.want)
		}
	}
}

func TestReadPEBuildInfoMatchesRuntime(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("runtime buildinfo unavailable")
	}
	got, err := readPEBuildInfo(exe)
	if err != nil {
		t.Fatalf("readPEBuildInfo(%s): %v", exe, err)
	}
	if got.Main.Path != want.Main.Path || got.GoVersion != want.GoVersion {
		t.Fatalf("readPEBuildInfo = (%q, %q), want (%q, %q)", got.Main.Path, got.GoVersion, want.Main.Path, want.GoVersion)
	}
}
