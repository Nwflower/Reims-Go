package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestInstallReportsLockedStagingCleanupFailure(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, download, "candidate")
	var staged string
	started, err := installWithStageWriter(exe, exe, download, false, func(src string, out *os.File) error {
		staged = out.Name()
		if err := writeExecutable(src, out); err != nil {
			t.Fatal(err)
		}
		path, err := windows.UTF16PtrFromString(staged)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := windows.CloseHandle(handle); err != nil {
				t.Error(err)
			}
		})
		return nil
	}, startOK)
	var moveErr *os.LinkError
	var removeErr *os.PathError
	if started || !errors.As(err, &moveErr) || moveErr.Old != staged || moveErr.New != exe ||
		!errors.As(err, &removeErr) || removeErr.Op != "remove" || removeErr.Path != staged ||
		!errors.Is(removeErr, windows.ERROR_SHARING_VIOLATION) || !strings.Contains(err.Error(), removeErr.Error()) {
		t.Fatalf("missing move or cleanup failure: started=%v err=%v", started, err)
	}
	if read(t, exe) != "running" || read(t, staged) != "candidate" {
		t.Fatal("failed installation changed the original executable or staged bytes")
	}
	// A locked abandoned staging file must not block a subsequent retry.
	retried, retryErr := install(exe, exe, download, false, startOK)
	if !retried || retryErr != nil {
		t.Fatalf("retry with locked abandoned staging failed: started=%v err=%v", retried, retryErr)
	}
	if read(t, exe) != "candidate" {
		t.Fatalf("exe after retry = %q, want candidate", read(t, exe))
	}
}

func TestInstallFinishesLockedBackupsAtStartup(t *testing.T) {
	const release = "reims-go-v1.1.0-windows-amd64.exe"
	for _, tc := range []struct {
		name, running string
		keepOld       bool
		cleanup       func(string)
	}{
		{"versioned/stable", "reims-go-v1.0.0-windows-amd64.exe", false, Cleanup},
		{"versioned/keep-old", "reims-go-v1.0.0-windows-amd64.exe", true, CleanupStaging},
		{"fixed/stable", "portable.exe", false, Cleanup},
		{"fixed/keep-old", "portable.exe", true, CleanupStaging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, tc.running)
			target := Target(exe, release)
			download := filepath.Join(t.TempDir(), release)
			write(t, exe, "running")
			write(t, exe+".old", "historical")
			write(t, download, "candidate")
			owners := []string{exe}
			if target != exe {
				write(t, target, "previous target")
				owners = append(owners, target)
			}
			var handles []windows.Handle
			closeHandles := func() {
				for _, handle := range handles {
					if err := windows.CloseHandle(handle); err != nil {
						t.Error(err)
					}
				}
				handles = nil
			}
			t.Cleanup(closeHandles)
			var backups []string
			started, err := install(exe, target, download, tc.keepOld, func() (bool, error) {
				for _, owner := range owners {
					matches, err := filepath.Glob(owner + rollbackSuffix + "*")
					if err != nil || len(matches) != 1 {
						t.Fatalf("expected one backup for %s, got %v, %v", owner, matches, err)
					}
					path, err := windows.UTF16PtrFromString(matches[0])
					if err != nil {
						t.Fatal(err)
					}
					handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
					if err != nil {
						t.Fatal(err)
					}
					handles = append(handles, handle)
					backups = append(backups, matches[0])
				}
				return startOK()
			})
			if !started || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("expected successful start with a backup diagnostic, got started=%v err=%v", started, err)
			}
			for _, backup := range backups {
				if !strings.Contains(err.Error(), backup) {
					t.Errorf("missing backup diagnostic for %s: %v", backup, err)
				}
			}
			tc.cleanup(target)
			closeHandles()
			tc.cleanup(target)

			if got := read(t, target); got != "candidate" {
				t.Fatalf("running executable = %q, want candidate", got)
			}
			for _, owner := range owners {
				matches, err := filepath.Glob(owner + rollbackSuffix + "*")
				if err != nil || len(matches) != 0 {
					t.Errorf("rollback files remain for %s: %v, %v", owner, matches, err)
				}
			}
			if !tc.keepOld {
				if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
					t.Fatalf("unexpected files after stable cleanup: %v, %v", files, err)
				}
				return
			}
			if got := read(t, exe+".old"); got != "historical" {
				t.Fatalf("historical backup = %q", got)
			}
			if got := read(t, retiredBackupPath(exe, backups[0])); got != "running" {
				t.Fatalf("previous running executable backup = %q", got)
			}
			want := 3
			if len(backups) == 2 {
				want++
				if got := read(t, retiredBackupPath(target, backups[1])); got != "previous target" {
					t.Fatalf("previous target backup = %q", got)
				}
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != want {
				t.Fatalf("unexpected files after keep-old cleanup: %v, %v", files, err)
			}
		})
	}
}

// A target backup locked without FILE_SHARE_DELETE until Install returns must
// be finished by the new executable's own startup cleanup, per channel.
func TestInstallRetiresLockedTargetBackupAtStartup(t *testing.T) {
	const release = "reims-go-v1.1.0-windows-amd64.exe"
	for _, tc := range []struct {
		name    string
		keepOld bool
		cleanup func(string)
	}{
		{"stable", false, Cleanup},
		{"keep-old", true, CleanupStaging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "reims-go-v1.0.0-windows-amd64.exe")
			target := Target(exe, release)
			download := filepath.Join(t.TempDir(), release)
			// Recovery copies left by a failed start have no marker and must
			// survive every startup cleanup, whether for another version or
			// for the target version itself.
			foreign := filepath.Join(dir, "reims-go-v1.2.0-windows-amd64.exe"+rollbackSuffix+"42")
			unmarkedSameVersion := target + rollbackSuffix + "99"
			write(t, exe, "running")
			write(t, target, "previous target")
			write(t, download, "candidate")
			write(t, foreign, "foreign recovery")
			write(t, unmarkedSameVersion, "same-version recovery")
			var handle windows.Handle
			locked := false
			unlock := func() {
				if locked {
					locked = false
					if err := windows.CloseHandle(handle); err != nil {
						t.Error(err)
					}
				}
			}
			t.Cleanup(unlock)
			var backup string
			started, err := install(exe, target, download, tc.keepOld, func() (bool, error) {
				matches, err := filepath.Glob(target + rollbackSuffix + "*")
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range matches {
					if m != unmarkedSameVersion {
						backup = m
					}
				}
				if backup == "" || len(matches) != 2 {
					t.Fatalf("expected one new target backup beside unmarked recovery, got %v", matches)
				}
				path, err := windows.UTF16PtrFromString(backup)
				if err != nil {
					t.Fatal(err)
				}
				handle, err = windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					t.Fatal(err)
				}
				locked = true
				return startOK()
			})
			if !started || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !strings.Contains(err.Error(), backup) {
				t.Fatalf("expected successful start with a target backup diagnostic, got started=%v err=%v", started, err)
			}
			if got := read(t, backup); got != "previous target" {
				t.Fatalf("locked target backup = %q", got)
			}
			// While the lock persists, startup cleanup leaves the pending work.
			tc.cleanup(target)
			if got := read(t, backup); got != "previous target" {
				t.Fatalf("target backup during lock = %q", got)
			}
			unlock()
			tc.cleanup(target)

			if got := read(t, target); got != "candidate" {
				t.Fatalf("running executable = %q, want candidate", got)
			}
			if got := read(t, foreign); got != "foreign recovery" {
				t.Fatalf("foreign recovery copy = %q", got)
			}
			if got := read(t, unmarkedSameVersion); got != "same-version recovery" {
				t.Fatalf("unmarked same-version recovery copy = %q", got)
			}
			for _, gone := range []string{backup, backup + pendingTargetSuffix} {
				if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected %s to be removed, got %v", gone, err)
				}
			}
			archived := retiredBackupPath(target, backup)
			if !tc.keepOld {
				if _, err := os.Lstat(archived); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stable cleanup archived the target backup: %v", err)
				}
				if files, err := os.ReadDir(dir); err != nil || len(files) != 3 {
					t.Fatalf("unexpected files after stable cleanup: %v, %v", files, err)
				}
				return
			}
			if got := read(t, archived); got != "previous target" {
				t.Fatalf("archived target backup = %q", got)
			}
			if got := read(t, exe+".old"); got != "running" {
				t.Fatalf("previous running executable backup = %q", got)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 5 {
				t.Fatalf("unexpected files after keep-old cleanup: %v, %v", files, err)
			}
		})
	}
}
