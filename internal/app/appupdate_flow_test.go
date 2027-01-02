package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/selfupdate"
	"github.com/Nwflower/reims-go/internal/version"
)

func TestDownloadAppUpdateVerifiesAgainstAssetDigest(t *testing.T) {
	body := []byte("reims-go v9.9.9 build")
	h := sha256.Sum256(body)
	good := hex.EncodeToString(h[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app.exe":
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	info := version.UpdateInfo{
		Latest: "v9.9.9", HasUpdate: true,
		AssetName: "reims-go-v9.9.9-windows-amd64.exe", AssetSize: int64(len(body)),
		DownloadURL: srv.URL + "/app.exe", AssetSHA256: good,
	}

	dir := t.TempDir()
	path, sum, err := selfupdate.Download(context.Background(), info, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum != good || filepath.Dir(path) != dir {
		t.Fatalf("path %s sum %s", path, sum)
	}

	info.AssetSHA256 = strings.Repeat("0", 64)
	if _, _, err := selfupdate.Download(context.Background(), info, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("a hash mismatch must fail, got %v", err)
	}

	info.AssetSHA256 = ""
	if _, _, err := selfupdate.Download(context.Background(), info, t.TempDir(), nil); err == nil {
		t.Fatal("missing asset digest must fail")
	}
}

func TestDownloadAppUpdateExtractsZipAndVerifiesDigest(t *testing.T) {
	exePayload := []byte("MZ-reims-go-zip-update-binary")
	exeHash := sha256.Sum256(exePayload)
	wantExeSum := hex.EncodeToString(exeHash[:])

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("reims-go-v9.9.9-windows-amd64.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(exePayload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := buf.Bytes()
	zipHash := sha256.Sum256(zipBytes)
	wantZipSum := hex.EncodeToString(zipHash[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app.zip" {
			_, _ = w.Write(zipBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dir := t.TempDir()
	info := version.UpdateInfo{
		Latest:      "v9.9.9",
		HasUpdate:   true,
		AssetName:   "reims-go-v9.9.9-windows-amd64.zip",
		AssetSize:   int64(len(zipBytes)),
		DownloadURL: srv.URL + "/app.zip",
		AssetSHA256: wantZipSum,
	}
	gotPath, gotSum, err := selfupdate.Download(context.Background(), info, dir, nil)
	if err != nil {
		t.Fatalf("selfupdate.Download(zip): %v", err)
	}
	if filepath.Base(gotPath) != "reims-go-v9.9.9-windows-amd64.exe" {
		t.Fatalf("extracted path = %s, want reims-go-v9.9.9-windows-amd64.exe", gotPath)
	}
	if gotSum != wantExeSum {
		t.Fatalf("extracted exe sum = %s, want %s", gotSum, wantExeSum)
	}
	gotBody, err := os.ReadFile(gotPath)
	if err != nil || !bytes.Equal(gotBody, exePayload) {
		t.Fatalf("extracted exe content mismatch: %q, err=%v", gotBody, err)
	}
}

func TestInAppUpdateDrainsAndRollsBack(t *testing.T) {
	for _, mode := range []string{"install failure", "timeout", "session busy", "recovery busy"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
			a := &App{cfg: &config.Config{DataRoot: root}}
			a.shell.core.AcquireVMMutation = config.AcquireVMMutation
			body := []byte("candidate")
			sum := sha256.Sum256(body)
			r := &a.updates.ready
			r.path = filepath.Join(root, "update.exe")
			r.sha256 = hex.EncodeToString(sum[:])
			if err := os.WriteFile(r.path, body, 0600); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				store := journal.NewStore(root)
				called := false
				denied := errors.New("install denied")
				install := func(_, _, _ string, _ bool, _ []string) (bool, error) {
					called = true
					if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrRecoveryInProgress) {
						t.Error("no recovery lock", err)
					}
					if h, err := store.TryAcquireSessionLock(); !errors.Is(err, journal.ErrSessionActive) {
						if h != nil {
							h.Release()
						}
						t.Error("no session lock", err)
					}
					return false, denied
				}
				switch mode {
				case "session busy", "recovery busy":
					acquire := store.TryAcquireSessionLock
					if mode == "recovery busy" {
						acquire = store.TryAcquireRecoveryLock
					}
					h, err := acquire()
					if err != nil {
						t.Fatal(err)
					}
					err = a.installAppUpdate(install)
					h.Release()
					if !errors.Is(err, corectl.ErrUpdateBlockedByNativeSession) || called {
						t.Fatal(err)
					}
				default:
					finish, err := a.beginVMStart()
					if err != nil {
						t.Fatal(err)
					}
					result := make(chan error, 1)
					go func() { result <- a.installAppUpdate(install) }()
					synctest.Wait()
					a.mu.Lock()
					reserved := a.shell.quitMode == "update"
					a.mu.Unlock()
					if called || len(result) > 0 || !reserved {
						t.Fatal("did not wait for mutation")
					}
					if !r.TryLock() {
						t.Fatal("held ready lock during drain")
					}
					r.Unlock()
					if mode == "timeout" {
						time.Sleep(31 * time.Second)
						if err := <-result; !errors.Is(err, context.DeadlineExceeded) || called {
							t.Fatal(err)
						}
						finish()
					} else {
						finish()
						if err := <-result; !errors.Is(err, denied) || !called {
							t.Fatal(err)
						}
					}
				}
				if err := store.CheckPreflightClean(); err != nil {
					t.Fatal(err)
				}
				end, err := a.beginVMStart()
				if err != nil {
					t.Fatalf("admission not resumed: %v", err)
				}
				end()
			})
		})
	}
}

func TestInstallAppUpdateGuards(t *testing.T) {
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	cfg.Locale = i18n.EnUS
	a := &App{cfg: cfg}
	refuseSwap := func(_, _, _ string, _ bool, _ []string) (bool, error) {
		t.Fatal("invalid update reached swap")
		return false, nil
	}

	a.updates.ready.Lock()
	a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = "", "", ""
	a.updates.ready.Unlock()
	if err := a.installAppUpdate(refuseSwap); err == nil || !strings.Contains(err.Error(), "Download the update first") {
		t.Fatalf("nothing downloaded: got %v", err)
	}

	// A file that no longer matches its verified hash is refused before any swap.
	f := filepath.Join(t.TempDir(), "reims-go-v9.9.9-windows-amd64.exe")
	if err := os.WriteFile(f, []byte("swapped after download"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.updates.ready.Lock()
	a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = "v9.9.9", f, strings.Repeat("a", 64)
	a.updates.ready.Unlock()
	if err := a.installAppUpdate(refuseSwap); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("changed file: got %v", err)
	}
	a.updates.ready.Lock()
	cleared := a.updates.ready.path == ""
	a.updates.ready.Unlock()
	if !cleared {
		t.Fatal("a changed download must be forgotten")
	}
}

func TestInstallAppUpdateReadyStateFollowsProcessStart(t *testing.T) {
	startErr := errors.New("process creation denied")
	releaseErr := errors.New("release handle failed")
	for _, tc := range []struct {
		name    string
		started bool
		err     error
	}{
		{"start_failure", false, startErr},
		{"started", true, nil},
		{"started_with_release_error", true, releaseErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ver = "v9.9.9"
			cfg := config.Default()
			cfg.DataRoot = t.TempDir()
			cfg.Locale = i18n.EnUS
			a := &App{cfg: cfg}
			t.Cleanup(func() {
				if a.shell.releaseUpdate != nil {
					a.shell.releaseUpdate()
				}
			})
			candidate := filepath.Join(t.TempDir(), "reims-go-v9.9.9-windows-amd64.exe")
			body := []byte("verified update")
			if err := os.WriteFile(candidate, body, 0o644); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(body)
			sum := hex.EncodeToString(digest[:])
			a.updates.ready.Lock()
			a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = ver, candidate, sum
			a.updates.ready.Unlock()

			synctest.Test(t, func(t *testing.T) {
				calls := 0
				install := func(_, _, path string, _ bool, _ []string) (bool, error) {
					calls++
					if path != candidate {
						t.Fatalf("install path = %q, want %q", path, candidate)
					}
					return tc.started, tc.err
				}
				err := a.installAppUpdate(install)
				a.updates.ready.Lock()
				gotVersion, gotPath, gotSum := a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256
				a.updates.ready.Unlock()
				if tc.started {
					if err != nil || gotVersion != "" || gotPath != "" || gotSum != "" {
						t.Fatalf("started update: err=%v, ready state=%q, %q, %q", err, gotVersion, gotPath, gotSum)
					}
					if err := a.installAppUpdate(install); err == nil || !strings.Contains(err.Error(), "Download the update first") || calls != 1 {
						t.Fatalf("consumed update: err=%v, install calls=%d", err, calls)
					}
					synctest.Wait()
					time.Sleep(300 * time.Millisecond)
					synctest.Wait()
					return
				}
				if !errors.Is(err, startErr) || gotVersion != ver || gotPath != candidate || gotSum != sum {
					t.Fatalf("failed start: err=%v, ready state=%q, %q, %q", err, gotVersion, gotPath, gotSum)
				}
				if err := a.installAppUpdate(install); !errors.Is(err, startErr) || calls != 2 {
					t.Fatalf("retry: err=%v, install calls=%d", err, calls)
				}
			})
			if a.shell.allowQuit != tc.started {
				t.Fatalf("quit requested = %v, started=%v", a.shell.allowQuit, tc.started)
			}
			if a.shell.quitMode != "" {
				t.Fatalf("quitMode = %q, want empty", a.shell.quitMode)
			}
		})
	}
}

func TestInstallAppUpdateRefusesDuringDataMigrationAndReservesQuit(t *testing.T) {
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	cfg.Locale = i18n.EnUS
	a := &App{cfg: cfg}
	t.Cleanup(func() {
		if a.shell.releaseUpdate != nil {
			a.shell.releaseUpdate()
		}
	})
	candidate := filepath.Join(t.TempDir(), "reims-go-v9.9.9-windows-amd64.exe")
	body := []byte("verified update")
	if err := os.WriteFile(candidate, body, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	sum := hex.EncodeToString(digest[:])
	a.updates.ready.Lock()
	a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = "v9.9.9", candidate, sum
	a.updates.ready.Unlock()

	a.mu.Lock()
	a.shell.migratingData = true
	a.mu.Unlock()
	called := false
	err := a.installAppUpdate(func(_, _, _ string, _ bool, _ []string) (bool, error) {
		called = true
		return true, nil
	})
	if err == nil || called {
		t.Fatalf("expected refusal during migration, got err=%v called=%v", err, called)
	}
	a.mu.Lock()
	a.shell.migratingData = false
	a.mu.Unlock()

	synctest.Test(t, func(t *testing.T) {
		var modeDuringInstall string
		err := a.installAppUpdate(func(_, _, _ string, _ bool, _ []string) (bool, error) {
			a.mu.Lock()
			modeDuringInstall = a.shell.quitMode
			a.mu.Unlock()
			return true, nil
		})
		if err != nil {
			t.Fatalf("install failed: %v", err)
		}
		if modeDuringInstall != "update" {
			t.Fatalf("quitMode during install = %q, want update", modeDuringInstall)
		}
		a.mu.Lock()
		modeBeforeQuit := a.shell.quitMode
		a.mu.Unlock()
		if modeBeforeQuit != "update" {
			t.Fatalf("quitMode before delayed quit = %q, want update", modeBeforeQuit)
		}
		synctest.Wait()
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
	})
	if !a.shell.allowQuit || a.shell.quitMode != "" {
		t.Fatalf("post-quit state: allowQuit=%v quitMode=%q", a.shell.allowQuit, a.shell.quitMode)
	}
}

func TestFinishAppUpdatePreservesOldOnAlphaAndDev(t *testing.T) {
	for _, tc := range []struct {
		channel  string
		wantKept bool
	}{
		{version.ChannelStable, false},
		{version.ChannelAlpha, true},
		{version.ChannelDev, true},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			binDir := t.TempDir()
			dataRoot := t.TempDir()
			exe := filepath.Join(binDir, "reims-go.exe")
			oldExe := exe + ".old"
			newStaged := exe + ".new"
			dlDir := appUpdateDir(dataRoot)
			dlFile := filepath.Join(dlDir, "reims-go-v0.2.9-alpha.1-windows-amd64.exe")

			for _, p := range []string{exe, oldExe, newStaged} {
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(dlDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dlFile, []byte("installer"), 0o644); err != nil {
				t.Fatal(err)
			}

			cfg := config.Default()
			cfg.DataRoot = dataRoot
			cfg.AppUpdateChannel = tc.channel
			a := &App{cfg: cfg, shell: desktopShellController{launch: appwindow.WindowArgs{WaitPID: 12345}}}
			a.finishAppUpdateWithExe(exe)

			// Aborted staging .new is always cleaned up.
			if _, err := os.Stat(newStaged); !os.IsNotExist(err) {
				t.Fatalf("channel %s: expected .new staging file removed", tc.channel)
			}

			_, oldErr := os.Stat(oldExe)
			_, dlErr := os.Stat(dlFile)
			if tc.wantKept {
				if oldErr != nil {
					t.Fatalf("channel %s: expected .old backup preserved, err=%v", tc.channel, oldErr)
				}
				if dlErr != nil {
					t.Fatalf("channel %s: expected downloaded installer preserved, err=%v", tc.channel, dlErr)
				}
			} else {
				if !os.IsNotExist(oldErr) {
					t.Fatalf("channel %s: expected .old backup removed", tc.channel)
				}
				if !os.IsNotExist(dlErr) {
					t.Fatalf("channel %s: expected downloaded installer removed", tc.channel)
				}
			}
		})
	}
}
