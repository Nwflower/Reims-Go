//go:build windows

package reims

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	rt "github.com/Nwflower/reims-go/internal/runtime"
	"golang.org/x/sys/windows"
)

func TestLegacyResumeRollback(t *testing.T) {
	for _, edit := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "vm.toml")
		raw := []byte("# sealed\r\nextra_args = [\r\n  '-no-reboot', # original\r\n]\r\n[future]\r\nextra_args = ['unchanged']\r\n")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		hash, err := suspendConfigHash(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stageLegacyConfig(dir, "", hash); err != nil {
			t.Fatal(err)
		}
		staged, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(staged), "-incoming") || !strings.Contains(string(staged), "['unchanged']") {
			t.Fatalf("staged %q: %v", staged, err)
		}
		pin, err := pinConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err == nil {
			t.Fatal("sealed config replaced while ctl was reading")
		}
		pin.Close()
		if edit {
			if err := os.WriteFile(path, []byte("# user's replacement"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := restoreLegacyConfig(dir); err == nil {
				t.Fatal("edited configuration overwritten")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "# user's replacement" {
				t.Fatalf("edit lost: %q: %v", data, err)
			}
			path = filepath.Join(dir, resumeBackup)
		} else if err := restoreLegacyConfig(dir); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(raw) {
			t.Fatalf("original changed: %q: %v", data, err)
		}
	}
}

func TestSuspendFileOperationsRetrySharingViolation(t *testing.T) {
	for _, action := range []string{"seal", "rename", "remove"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			state := SuspendStatePath(dir)
			staged := state + ".tmp"
			media := filepath.Join(dir, "disk.qcow2")
			const contents = "snapshot data"
			const tail = "final migration bytes"
			for _, path := range []string{staged, media, filepath.Join(dir, "vm.toml")} {
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path, err := windowsDiskPath(staged)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE,
				windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
				windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			release, closed := make(chan struct{}), make(chan struct{})
			var closeErr error
			go func() {
				<-release
				if action == "seal" {
					if _, err := windows.SetFilePointer(handle, 0, nil, windows.FILE_END); err != nil {
						t.Errorf("seek simulated QEMU handle: %v", err)
					} else {
						var written uint32
						if err := windows.WriteFile(handle, []byte(tail), &written, nil); err != nil || written != uint32(len(tail)) {
							t.Errorf("append through simulated QEMU handle = %d, %v", written, err)
						}
					}
				}
				closeErr = windows.CloseHandle(handle)
				close(closed)
			}()
			releaseHandle := sync.OnceFunc(func() {
				close(release)
				<-closed
				if closeErr != nil {
					t.Errorf("close simulated QEMU handle: %v", closeErr)
				}
			})
			t.Cleanup(releaseHandle)
			oldSleep := sleepBeforeSuspendFileRetry
			t.Cleanup(func() { sleepBeforeSuspendFileRetry = oldSleep })
			retries := 0
			sleepBeforeSuspendFileRetry = func(delay time.Duration) {
				retries++
				if retries != 1 || delay != 25*time.Millisecond {
					t.Fatalf("retry %d after %v", retries, delay)
				}
				if action == "seal" {
					if _, err := os.Lstat(SuspendMetaPath(dir) + ".tmp"); !os.IsNotExist(err) {
						t.Fatalf("staged metadata exists before the writer closes: %v", err)
					}
				}
				releaseHandle()
			}

			switch action {
			case "seal":
				detail := VMDetail{Directory: dir}
				info, err := SealSuspend(detail, rt.Installed{}, []string{media})
				if err != nil || info.VMStateSize != int64(len(contents)+len(tail)) || !HasSuspendState(dir) {
					t.Fatalf("seal = %+v, %v", info, err)
				}
				if files, err := ValidateSuspendFiles(detail, rt.Installed{}); err != nil || files.State != state {
					t.Fatalf("validate sealed snapshot = %q, %v", files.State, err)
				}
			case "rename":
				if err := renameSuspendFile(staged, state); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(state); err != nil || string(data) != contents {
					t.Fatalf("renamed state = %q, %v", data, err)
				}
			case "remove":
				if err := RemoveSuspendFile(staged); err != nil {
					t.Fatal(err)
				}
			}
			if retries != 1 {
				t.Fatalf("retries = %d, want 1", retries)
			}
			if _, err := os.Lstat(staged); !os.IsNotExist(err) {
				t.Fatalf("staged state still present or inaccessible: %v", err)
			}
		})
	}
}

func TestSuspendFileOperationsDoNotRetryPermanentErrors(t *testing.T) {
	oldSleep := sleepBeforeSuspendFileRetry
	t.Cleanup(func() { sleepBeforeSuspendFileRetry = oldSleep })
	sleepBeforeSuspendFileRetry = func(time.Duration) { t.Fatal("permanent error was retried") }

	dir := t.TempDir()
	staged := SuspendStatePath(dir) + ".tmp"
	if err := os.Mkdir(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SealSuspend(VMDetail{Directory: dir}, rt.Installed{}, []string{"disk"}); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("seal with staged directory = %v, want access denied", err)
	}
	file := filepath.Join(staged, "preserved")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameSuspendFile(file, staged); err == nil {
		t.Fatal("rename over a directory succeeded")
	}
	if err := RemoveSuspendFile(staged); !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
		t.Fatalf("remove nonempty directory = %v", err)
	}
	missing := SuspendStatePath(dir)
	if _, err := openStagedSuspendState(missing); !os.IsNotExist(err) {
		t.Fatalf("open missing state = %v", err)
	}
	if err := RemoveSuspendFile(missing); err != nil {
		t.Fatalf("remove missing state = %v", err)
	}
}

func TestSuspendFileRetryBoundsLockViolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		attempts := 0
		want := &os.PathError{Op: "remove", Path: "state", Err: windows.ERROR_LOCK_VIOLATION}
		err := retrySuspendFileOperation(func() error {
			attempts++
			return want
		})
		if elapsed := time.Since(start); err != want || attempts <= 1 || elapsed != 5*time.Second {
			t.Fatalf("retry = %v, %d attempts in %v", err, attempts, elapsed)
		}
	})
}

func TestLegacyJournalDiagnosticsAndDirectoryLockIsolation(t *testing.T) {
	t.Run("missing backup names backup and journal", func(t *testing.T) {
		for _, edited := range []bool{false, true} {
			dir := t.TempDir()
			path := filepath.Join(dir, "vm.toml")
			raw := []byte("extra_args = ['-no-reboot']\n")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			hash, err := suspendConfigHash(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stageLegacyConfig(dir, "", hash); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(dir, resumeBackup)
			if err := os.Remove(backup); err != nil {
				t.Fatal(err)
			}
			if edited {
				if err := os.WriteFile(path, []byte("extra_args = ['-v']\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err = restoreLegacyConfig(dir)
			if err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), resumeBackup) || !strings.Contains(err.Error(), resumeMarker) {
				t.Fatalf("restoreLegacyConfig(edited=%v) = %v, want diagnostic naming backup and journal", edited, err)
			}
			// Pure directory locking stays available so unrelated inventory barriers are not poisoned.
			release, lockErr := LockVMDirectory(dir)
			if lockErr != nil {
				t.Fatalf("LockVMDirectory failed on damaged journal: %v", lockErr)
			}
			release()
			if _, opErr := LockVMOperation(dir); opErr == nil {
				t.Fatal("LockVMOperation succeeded despite missing backup")
			}
		}
	})

	t.Run("corrupt journal names marker and allows directory lock", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, resumeMarker), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LockVMOperation(dir); err == nil || !strings.Contains(err.Error(), resumeMarker) {
			t.Fatalf("LockVMOperation = %v, want corrupt journal diagnostic naming %s", err, resumeMarker)
		}
		release, err := LockVMDirectory(dir)
		if err != nil {
			t.Fatalf("LockVMDirectory = %v", err)
		}
		release()
	})
}
