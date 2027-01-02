//go:build windows && !bindings

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/corehost"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uishell"
	"golang.org/x/sys/windows"
)

func TestResolveWebviewUserDataPath(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	configDir := filepath.Join(root, "roaming")
	locFile := filepath.Join(root, "isolated", "location.json")

	cases := []struct {
		name string
		in   webviewPaths
		want string
	}{
		{
			name: "normal prefers LocalAppData cache dir",
			in:   webviewPaths{cacheDir: cacheDir, configDir: configDir},
			want: filepath.Join(cacheDir, "reims-go", "webview2"),
		},
		{
			name: "normal falls back to AppData config dir when cache dir empty",
			in:   webviewPaths{cacheDir: "", configDir: configDir},
			want: filepath.Join(configDir, "reims-go", "webview2"),
		},
		{
			name: "normal ignores relative cache dir and falls back to config dir",
			in:   webviewPaths{cacheDir: "relative-cache", configDir: configDir},
			want: filepath.Join(configDir, "reims-go", "webview2"),
		},
		{
			name: "normal returns empty when both bases unavailable",
			in:   webviewPaths{},
			want: "",
		},
		{
			name: "firstRun isolates next to location file",
			in:   webviewPaths{cacheDir: cacheDir, configDir: configDir, locationFile: locFile, firstRun: true},
			want: filepath.Join(filepath.Dir(locFile), "webview2"),
		},
		{
			name: "firstRun without location file returns empty",
			in:   webviewPaths{cacheDir: cacheDir, configDir: configDir, firstRun: true},
			want: "",
		},
		{
			name: "dev build isolates into webview2-dev under cache dir",
			in:   webviewPaths{cacheDir: cacheDir, configDir: configDir, devBuild: true},
			want: filepath.Join(cacheDir, "reims-go", "webview2-dev"),
		},
		{
			name: "dev build falls back to webview2-dev under config dir",
			in:   webviewPaths{configDir: configDir, devBuild: true},
			want: filepath.Join(configDir, "reims-go", "webview2-dev"),
		},
		{
			name: "firstRun keeps webview2 next to location file even in dev build",
			in:   webviewPaths{cacheDir: cacheDir, configDir: configDir, locationFile: locFile, firstRun: true, devBuild: true},
			want: filepath.Join(filepath.Dir(locFile), "webview2"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveWebviewUserDataPath(tc.in)
			if got != tc.want {
				t.Fatalf("resolveWebviewUserDataPath(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func makeFakeWebviewProfile(t *testing.T, parentDir, marker string, modTime time.Time) {
	t.Helper()
	eb := filepath.Join(parentDir, webviewProfileDirName)
	leveldb := filepath.Join(eb, "Default", "Local Storage", "leveldb")
	if err := os.MkdirAll(leveldb, 0o755); err != nil {
		t.Fatal(err)
	}
	localState := filepath.Join(eb, "Local State")
	prefs := filepath.Join(eb, "Default", "Preferences")
	markerFile := filepath.Join(leveldb, "marker.txt")
	for path, content := range map[string]string{
		localState: `{"profile":"` + marker + `"}`,
		prefs:      `{"marker":"` + marker + `"}`,
		markerFile: marker,
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(leveldb, modTime, modTime)
	_ = os.Chtimes(eb, modTime, modTime)
}

func TestPrepareWebviewUserDataFreshInstall(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	cfgDir := filepath.Join(roamingDir, "reims-go")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	locPath := filepath.Join(cfgDir, "location.json")
	if err := os.WriteFile(locPath, []byte(`{"data_root":"D:\\Data\\reims-go"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go-v0.3.2-windows-amd64.exe",
	})
	want := filepath.Join(cacheDir, "reims-go", "webview2")
	if got != want {
		t.Fatalf("prepareWebviewUserDataWithPaths = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected target dir %q to exist: %v", want, err)
	}
	if _, err := os.Stat(filepath.Join(want, webviewProfileDirName)); !os.IsNotExist(err) {
		t.Fatalf("fresh install should not fabricate EBWebView; stat err = %v", err)
	}
	if _, err := os.Stat(locPath); err != nil {
		t.Fatalf("reims-go location.json must remain intact: %v", err)
	}
}

func TestPrepareWebviewUserDataMigratesNewestLegacyProfile(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	now := time.Now().Truncate(time.Second)

	oldDir := filepath.Join(roamingDir, "reims-go-v0.2.16-windows-amd64.exe")
	newDir := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
	makeFakeWebviewProfile(t, oldDir, "old-v0.2.16", now.Add(-2*time.Hour))
	makeFakeWebviewProfile(t, newDir, "new-v0.3.1", now.Add(-1*time.Hour))

	// Simulate an abandoned cross-volume staging directory that must be swept first.
	target := filepath.Join(cacheDir, "reims-go", "webview2")
	stale := filepath.Join(target, webviewMigratePrefix+"stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go-v0.3.2-windows-amd64.exe",
	})
	if got != target {
		t.Fatalf("got %q, want %q", got, target)
	}
	raw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
	if err != nil {
		t.Fatalf("expected migrated marker file: %v", err)
	}
	if string(raw) != "new-v0.3.1" {
		t.Fatalf("migrated profile marker = %q, want %q", string(raw), "new-v0.3.1")
	}
	for _, legacy := range []struct {
		dir    string
		marker string
	}{
		{oldDir, "old-v0.2.16"},
		{newDir, "new-v0.3.1"},
	} {
		legacyRaw, err := os.ReadFile(filepath.Join(legacy.dir, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(legacyRaw) != legacy.marker {
			t.Fatalf("legacy copy %q must remain intact: got %q (err=%v)", legacy.dir, string(legacyRaw), err)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale migration temp dir should be cleaned, stat err = %v", err)
	}
}

func TestPrepareWebviewUserDataPreservesExistingTargetProfile(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	now := time.Now().Truncate(time.Second)

	target := filepath.Join(cacheDir, "reims-go", "webview2")
	makeFakeWebviewProfile(t, target, "existing-target", now.Add(-2*time.Hour))

	legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
	makeFakeWebviewProfile(t, legacy, "newer-legacy", now.Add(-1*time.Hour))

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go-v0.3.2-windows-amd64.exe",
	})
	if got != target {
		t.Fatalf("got %q, want %q", got, target)
	}

	raw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "existing-target" {
		t.Fatalf("existing target profile was overwritten: got %q", string(raw))
	}
	if _, err := os.Stat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
		t.Fatalf("prepare must not touch legacy dir when target already exists: %v", err)
	}
}

func TestPrepareWebviewUserDataMigrationPreservesExtraUserFiles(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	now := time.Now().Truncate(time.Second)

	legacy := filepath.Join(roamingDir, "reims-go.exe")
	makeFakeWebviewProfile(t, legacy, "from-fixed-exe", now)
	keepFile := filepath.Join(legacy, "user-note.txt")
	if err := os.WriteFile(keepFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	target := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go.exe",
	})
	raw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
	if err != nil || string(raw) != "from-fixed-exe" {
		t.Fatalf("expected EBWebView to migrate, got %q (err=%v)", string(raw), err)
	}
	if _, err := os.Stat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
		t.Fatalf("legacy EBWebView copy must remain intact: %v", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("extra user file inside legacy dir must not be deleted: %v", err)
	}
}

func TestPrepareWebviewUserDataFirstRunIsolation(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	locFile := filepath.Join(root, "scratch", "location.json")
	now := time.Now().Truncate(time.Second)

	legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
	makeFakeWebviewProfile(t, legacy, "real-user-profile", now)

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:     cacheDir,
		configDir:    roamingDir,
		locationFile: locFile,
		exeName:      "reims-go-v0.3.2-windows-amd64.exe",
		firstRun:     true,
	})
	want := filepath.Join(filepath.Dir(locFile), "webview2")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(got, webviewProfileDirName)); !os.IsNotExist(err) {
		t.Fatalf("firstRun must not migrate real user profile into scratch dir; err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
		t.Fatalf("firstRun must not touch real roaming profile: %v", err)
	}
}

type webviewReadyTestHost struct {
	uihost.UIHost
	pong func(...any)
}

func (h *webviewReadyTestHost) EventsOn(_ context.Context, name string, fn func(...any)) func() {
	if name == "reims:ui-pong" {
		h.pong = fn
	}
	return func() {}
}

func (h *webviewReadyTestHost) EventsEmit(_ context.Context, name string, _ ...any) {
	if name == "reims:ui-ping" && h.pong != nil {
		h.pong()
	}
}

func (h *webviewReadyTestHost) Quit(context.Context) {}

func runWebviewReadyHandshake(t *testing.T, webviewPath string) {
	t.Helper()
	pid := os.Getpid()
	ct, ok := host.ProcessCreateTime(uint32(pid))
	if !ok {
		t.Fatal("missing process creation time")
	}
	peer := coreipc.Peer{PID: pid, CreateTime100ns: ct}

	var bridge corehost.Bridge
	var conn uihost.Connection
	bridge.AttachUI = func(h uihost.UIHost) {
		conn.Replace(t.Context(), h, func() {})
	}
	var token coreipc.Token
	token.Generate()
	listener, err := bridge.Listen(token, peer, &app.App{}, app.Lifecycle{
		DetachUI:      conn.DetachUI,
		OnBeforeClose: func(context.Context) bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	accepted := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		accepted <- err
	}()

	hostStub := &webviewReadyTestHost{}
	shell := &uishell.Shell{Host: hostStub, Emit: hostStub.EventsEmit}
	if _, err := shell.Connect(t.Context(), uishell.Credentials{
		Endpoint:            listener.Endpoint(),
		Token:               token,
		Core:                peer,
		WebviewUserDataPath: webviewPath,
	}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shell.Close()
		bridge.DetachUI()
	}()
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bridge accept")
	}
	shell.Startup(t.Context())
	if err := shell.Ready(t.Context()); err != nil {
		t.Fatalf("shell.Ready failed: %v", err)
	}
}

func TestPrepareWebviewUserDataRollbackWriteAndReupgradeToReady(t *testing.T) {
	t.Run("rollback writes new preferences then re-upgrade reaches Ready preserving legacy copy", func(t *testing.T) {
		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		now := time.Now().Truncate(time.Second)

		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "v1-pref", now.Add(-2*time.Hour))
		target := filepath.Join(cacheDir, "reims-go", "webview2")

		// Step 1: initial upgrade copies legacy profile into fixed target and reaches Ready.
		gotFirst := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:  cacheDir,
			configDir: roamingDir,
			exeName:   "reims-go-v0.3.2-windows-amd64.exe",
		})
		if gotFirst != target {
			t.Fatalf("first upgrade path = %q, want %q", gotFirst, target)
		}
		runWebviewReadyHandshake(t, gotFirst)

		// Step 2: user rolls back to old client and writes new preferences into its legacy profile.
		makeFakeWebviewProfile(t, legacy, "rollback-new-pref", now)

		// Step 3: user upgrades again and reaches Ready; newly written legacy preferences must survive.
		gotSecond := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:  cacheDir,
			configDir: roamingDir,
			exeName:   "reims-go-v0.3.2-windows-amd64.exe",
		})
		if gotSecond != target {
			t.Fatalf("re-upgrade path = %q, want %q", gotSecond, target)
		}
		runWebviewReadyHandshake(t, gotSecond)

		targetRaw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(targetRaw) != "v1-pref" {
			t.Fatalf("target profile = %q (err=%v), want %q", string(targetRaw), err, "v1-pref")
		}
		legacyRaw, err := os.ReadFile(filepath.Join(legacy, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(legacyRaw) != "rollback-new-pref" {
			t.Fatalf("legacy rollback preferences lost after Ready: got %q (err=%v), want %q", string(legacyRaw), err, "rollback-new-pref")
		}
	})

	t.Run("empty target EBWebView migrates legacy profile and preserves legacy copy through Ready", func(t *testing.T) {
		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		now := time.Now().Truncate(time.Second)

		target := filepath.Join(cacheDir, "reims-go", "webview2")
		if err := os.MkdirAll(filepath.Join(target, webviewProfileDirName), 0o755); err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "unmigrated-pref", now)

		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:  cacheDir,
			configDir: roamingDir,
			exeName:   "reims-go-v0.3.2-windows-amd64.exe",
		})
		if got != target {
			t.Fatalf("upgrade path with empty target EBWebView = %q, want %q", got, target)
		}
		runWebviewReadyHandshake(t, got)

		targetRaw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(targetRaw) != "unmigrated-pref" {
			t.Fatalf("target profile = %q (err=%v), want %q", string(targetRaw), err, "unmigrated-pref")
		}
		legacyRaw, err := os.ReadFile(filepath.Join(legacy, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(legacyRaw) != "unmigrated-pref" {
			t.Fatalf("legacy copy must remain intact after Ready: got %q (err=%v)", string(legacyRaw), err)
		}
	})
}

func TestCopyWebviewProfileAtomically(t *testing.T) {
	root := t.TempDir()
	srcWrap := filepath.Join(root, "src")
	dstWrap := filepath.Join(root, "dst")
	if err := os.MkdirAll(dstWrap, 0o755); err != nil {
		t.Fatal(err)
	}
	makeFakeWebviewProfile(t, srcWrap, "cross-volume", time.Now())

	srcProfile := filepath.Join(srcWrap, webviewProfileDirName)
	for _, skipRel := range []string{
		filepath.Join("Crashpad", "reports", "dump.dmp"),
		filepath.Join("GrShaderCache", "blob.bin"),
		filepath.Join("Default", "Cache", "Cache_Data", "f_000001"),
		filepath.Join("Default", "Code Cache", "js", "entry.bin"),
		filepath.Join("Default", "GPUCache", "data_0"),
	} {
		p := filepath.Join(srcProfile, skipRel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("cache"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dstProfile := filepath.Join(dstWrap, webviewProfileDirName)
	if err := copyWebviewProfileAtomically(srcProfile, dstProfile, dstWrap, time.Time{}); err != nil {
		t.Fatalf("copyWebviewProfileAtomically failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dstProfile, "Default", "Local Storage", "leveldb", "marker.txt"))
	if err != nil || string(raw) != "cross-volume" {
		t.Fatalf("copied marker = %q, err = %v", string(raw), err)
	}
	for _, skippedDir := range []string{
		filepath.Join(dstProfile, "Crashpad"),
		filepath.Join(dstProfile, "GrShaderCache"),
		filepath.Join(dstProfile, "Default", "Cache"),
		filepath.Join(dstProfile, "Default", "Code Cache"),
		filepath.Join(dstProfile, "Default", "GPUCache"),
	} {
		if _, err := os.Lstat(skippedDir); !os.IsNotExist(err) {
			t.Errorf("rebuildable cache dir %q should be skipped during cross-volume copy; lstat err=%v", skippedDir, err)
		}
	}
	entries, err := os.ReadDir(dstWrap)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != webviewProfileDirName {
		t.Fatalf("unexpected entries in target dir after copy: %v", entries)
	}
}

func TestPrepareWebviewUserDataMigrationFailureFallsBack(t *testing.T) {
	origDelays, origRename := webviewRetryDelays, webviewRenameFn
	t.Cleanup(func() {
		webviewRetryDelays = origDelays
		webviewRenameFn = origRename
	})
	webviewRetryDelays = []time.Duration{0, 0}

	attempts := 0
	webviewRenameFn = func(oldpath, newpath string) error {
		attempts++
		return windows.ERROR_SHARING_VIOLATION
	}

	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
	makeFakeWebviewProfile(t, legacy, "locked-profile", time.Now())

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go-v0.3.2-windows-amd64.exe",
	})
	if got != legacy {
		t.Fatalf("got %q, want fallback %q", got, legacy)
	}
	if attempts != len(webviewRetryDelays)+1 {
		t.Fatalf("rename attempts = %d, want %d", attempts, len(webviewRetryDelays)+1)
	}
	target := filepath.Join(cacheDir, "reims-go", "webview2")
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed migration left entries in target dir: %v", entries)
	}
	if _, err := os.Lstat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
		t.Fatalf("legacy profile must remain intact after failed migration: %v", err)
	}
}

func TestPrepareWebviewUserDataCopyFallbackAndRetry(t *testing.T) {
	t.Run("retries transient lock on staging rename and preserves legacy copy", func(t *testing.T) {
		origDelays, origRename := webviewRetryDelays, webviewRenameFn
		t.Cleanup(func() {
			webviewRetryDelays = origDelays
			webviewRenameFn = origRename
		})
		webviewRetryDelays = []time.Duration{0, 0}

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "copy-ok", time.Now())

		stagingAttempts := 0
		webviewRenameFn = func(oldpath, newpath string) error {
			stagingAttempts++
			if stagingAttempts == 1 {
				return windows.ERROR_SHARING_VIOLATION
			}
			return os.Rename(oldpath, newpath)
		}

		target := filepath.Join(cacheDir, "reims-go", "webview2")
		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:  cacheDir,
			configDir: roamingDir,
			exeName:   "reims-go-v0.3.2-windows-amd64.exe",
		})
		if got != target {
			t.Fatalf("got %q, want %q", got, target)
		}
		if stagingAttempts != 2 {
			t.Fatalf("staging commit attempts = %d, want 2", stagingAttempts)
		}
		raw, err := os.ReadFile(filepath.Join(target, webviewProfileDirName, "Default", "Local Storage", "leveldb", "marker.txt"))
		if err != nil || string(raw) != "copy-ok" {
			t.Fatalf("migrated marker = %q, err = %v", string(raw), err)
		}
		if _, err := os.Lstat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
			t.Fatalf("legacy copy must remain intact after migration: %v", err)
		}
	})

	t.Run("copy commit failure falls back to legacy dir", func(t *testing.T) {
		origDelays, origRename := webviewRetryDelays, webviewRenameFn
		t.Cleanup(func() {
			webviewRetryDelays = origDelays
			webviewRenameFn = origRename
		})
		webviewRetryDelays = []time.Duration{0}

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "copy-fail", time.Now())
		srcProfile := filepath.Join(legacy, webviewProfileDirName)

		webviewRenameFn = func(oldpath, newpath string) error {
			return windows.ERROR_ACCESS_DENIED
		}

		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:  cacheDir,
			configDir: roamingDir,
			exeName:   "reims-go-v0.3.2-windows-amd64.exe",
		})
		if got != legacy {
			t.Fatalf("got %q, want fallback %q", got, legacy)
		}
		target := filepath.Join(cacheDir, "reims-go", "webview2")
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("failed copy left entries in target dir: %v", entries)
		}
		if _, err := os.Lstat(srcProfile); err != nil {
			t.Fatalf("legacy profile must remain intact after failed copy: %v", err)
		}
	})

	t.Run("budget timeout aborts copy and falls back to legacy dir", func(t *testing.T) {
		origNow := webviewNowFn
		t.Cleanup(func() {
			webviewNowFn = origNow
		})

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "copy-timeout", time.Now())
		srcProfile := filepath.Join(legacy, webviewProfileDirName)

		baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		calls := 0
		webviewNowFn = func() time.Time {
			calls++
			if calls == 1 {
				return baseNow
			}
			// Simulate the takeover migration budget expiring right as copy starts.
			return baseNow.Add(5 * time.Second)
		}

		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:      cacheDir,
			configDir:     roamingDir,
			exeName:       "reims-go-v0.3.2-windows-amd64.exe",
			migrateBudget: 4 * time.Second,
		})
		if got != legacy {
			t.Fatalf("got %q, want fallback %q", got, legacy)
		}
		target := filepath.Join(cacheDir, "reims-go", "webview2")
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("timed-out copy left entries in target dir: %v", entries)
		}
		if _, err := os.Lstat(srcProfile); err != nil {
			t.Fatalf("legacy profile must remain intact after timeout: %v", err)
		}
	})

	t.Run("sharing retry stops early when migration budget cannot fit next delay", func(t *testing.T) {
		origDelays, origRename, origNow := webviewRetryDelays, webviewRenameFn, webviewNowFn
		t.Cleanup(func() {
			webviewRetryDelays = origDelays
			webviewRenameFn = origRename
			webviewNowFn = origNow
		})
		webviewRetryDelays = []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}

		baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		webviewNowFn = func() time.Time { return baseNow }

		attempts := 0
		webviewRenameFn = func(oldpath, newpath string) error {
			attempts++
			return windows.ERROR_SHARING_VIOLATION
		}

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "budget-locked", time.Now())

		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:      cacheDir,
			configDir:     roamingDir,
			exeName:       "reims-go-v0.3.2-windows-amd64.exe",
			migrateBudget: 100 * time.Millisecond,
		})
		if got != legacy {
			t.Fatalf("got %q, want fallback %q", got, legacy)
		}
		if attempts != 1 {
			t.Fatalf("rename attempts = %d, want 1 when budget < retry delay", attempts)
		}
	})
}

func holdNamedMutex(t *testing.T, name string) {
	t.Helper()
	acquired := make(chan error, 1)
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ptr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			acquired <- err
			return
		}
		h, err := windows.CreateMutex(nil, true, ptr)
		if err != nil {
			acquired <- err
			return
		}
		defer windows.CloseHandle(h)
		acquired <- nil
		<-release
		_ = windows.ReleaseMutex(h)
	}()
	if err := <-acquired; err != nil {
		t.Fatalf("holdNamedMutex(%q): %v", name, err)
	}
	t.Cleanup(func() {
		close(release)
		<-done
	})
}

func TestPrepareWebviewUserDataMigrationLockTimeoutFallsBack(t *testing.T) {
	origTimeout := webviewMigrateLockTimeout
	t.Cleanup(func() { webviewMigrateLockTimeout = origTimeout })
	webviewMigrateLockTimeout = 20 * time.Millisecond

	t.Run("unmigrated target uses isolated fallback on lock timeout", func(t *testing.T) {
		lockName := fmt.Sprintf("reims-go-migrate-timeout-unmigrated-%d-%d", os.Getpid(), time.Now().UnixNano())
		holdNamedMutex(t, lockName)

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "waiting-for-migrator", time.Now())

		target := filepath.Join(cacheDir, "reims-go", "webview2")
		want := filepath.Join(cacheDir, "reims-go", webviewFallbackDirName)
		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:        cacheDir,
			configDir:       roamingDir,
			exeName:         "reims-go-v0.3.2-windows-amd64.exe",
			migrateLockName: lockName,
		})
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatalf("lock timeout must not create target dir; lstat err=%v", err)
		}
		if _, err := os.Lstat(want); !os.IsNotExist(err) {
			t.Fatalf("lock timeout must not pre-create fallback dir; lstat err=%v", err)
		}
		if _, err := os.Lstat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
			t.Fatalf("lock timeout must not touch legacy profile: %v", err)
		}
	})

	t.Run("empty target EBWebView uses isolated fallback on lock timeout", func(t *testing.T) {
		lockName := fmt.Sprintf("reims-go-migrate-timeout-empty-%d-%d", os.Getpid(), time.Now().UnixNano())
		holdNamedMutex(t, lockName)

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		target := filepath.Join(cacheDir, "reims-go", "webview2")
		if err := os.MkdirAll(filepath.Join(target, webviewProfileDirName), 0o755); err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
		makeFakeWebviewProfile(t, legacy, "waiting-empty-target", time.Now())

		want := filepath.Join(cacheDir, "reims-go", webviewFallbackDirName)
		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:        cacheDir,
			configDir:       roamingDir,
			exeName:         "reims-go-v0.3.2-windows-amd64.exe",
			migrateLockName: lockName,
		})
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("already migrated target stays active on lock timeout", func(t *testing.T) {
		lockName := fmt.Sprintf("reims-go-migrate-timeout-migrated-%d-%d", os.Getpid(), time.Now().UnixNano())
		holdNamedMutex(t, lockName)

		root := t.TempDir()
		cacheDir := filepath.Join(root, "local")
		roamingDir := filepath.Join(root, "roaming")
		target := filepath.Join(cacheDir, "reims-go", "webview2")
		makeFakeWebviewProfile(t, target, "already-migrated", time.Now())

		got := prepareWebviewUserDataWithPaths(webviewPaths{
			cacheDir:        cacheDir,
			configDir:       roamingDir,
			exeName:         "reims-go-v0.3.2-windows-amd64.exe",
			migrateLockName: lockName,
		})
		if got != target {
			t.Fatalf("got %q, want %q", got, target)
		}
	})
}

func TestPrepareWebviewUserDataDevBuildIsolation(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "local")
	roamingDir := filepath.Join(root, "roaming")
	legacy := filepath.Join(roamingDir, "reims-go-v0.3.1-windows-amd64.exe")
	makeFakeWebviewProfile(t, legacy, "prod-profile", time.Now())

	got := prepareWebviewUserDataWithPaths(webviewPaths{
		cacheDir:  cacheDir,
		configDir: roamingDir,
		exeName:   "reims-go-dev.exe",
		devBuild:  true,
	})
	want := filepath.Join(cacheDir, "reims-go", "webview2-dev")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected dev target dir %q to exist: %v", want, err)
	}
	if _, err := os.Lstat(filepath.Join(want, webviewProfileDirName)); !os.IsNotExist(err) {
		t.Fatalf("dev build must not migrate production legacy profile; lstat err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(cacheDir, "reims-go", "webview2")); !os.IsNotExist(err) {
		t.Fatalf("dev build must not create production webview2 dir; lstat err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(legacy, webviewProfileDirName)); err != nil {
		t.Fatalf("dev build must not touch production legacy profile: %v", err)
	}
}
