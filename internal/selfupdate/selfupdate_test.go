package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSwapAndCleanup(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go.exe")
	newExe := filepath.Join(t.TempDir(), "reims-go-v9.9.9-windows-amd64.exe")
	write(t, exe, "old build")
	write(t, newExe, "new build")
	write(t, exe+".old", "left over from an earlier update")

	if _, err := install(exe, exe, newExe, false, startOK); err != nil {
		t.Fatal(err)
	}
	if got := read(t, exe); got != "new build" {
		t.Fatalf("exe = %q, want the new build at the original path", got)
	}
	if got := read(t, exe+".old"); got != "old build" {
		t.Fatalf(".old = %q, want the replaced build", got)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatal("staged .new must not remain")
	}

	Cleanup(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatal("Cleanup must remove .old")
	}
	if got := read(t, exe); got != "new build" {
		t.Fatal("Cleanup must not touch the executable")
	}
}

func TestSwapLeavesExeOnFailure(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go.exe")
	write(t, exe, "old build")
	if _, err := install(exe, exe, filepath.Join(dir, "missing.exe"), false, startOK); err == nil {
		t.Fatal("a missing download must fail")
	}
	if got := read(t, exe); got != "old build" {
		t.Fatalf("exe changed after a failed swap: %q", got)
	}
	for _, p := range []string{exe + ".new", exe + ".old"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s left behind after a failed swap", filepath.Base(p))
		}
	}
}

func TestWritable(t *testing.T) {
	if err := Writable(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := Writable(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing folder is not writable")
	}
}

func TestTarget(t *testing.T) {
	dir := t.TempDir()
	asset := "reims-go-v0.2.6-windows-amd64.exe"
	cases := []struct{ running, want string }{
		{"reims-go-v0.2.5-windows-amd64.exe", asset},         // release name: follow the version
		{"reims-go-v0.2.6-alpha.1-windows-amd64.exe", asset}, // alpha release upgrades to stable name
		{"reims-go-v0.2.6-dev-66da194-windows-amd64.exe", asset},
		{"Reims-Go-V0.2.5-Windows-AMD64.exe", asset}, // case does not matter
		{"reims-go.exe", "reims-go.exe"},             // own name: keep it for shortcuts
		{"reims-go-v0.2.5-windows-amd64 (1).exe", "reims-go-v0.2.5-windows-amd64 (1).exe"},
	}
	for _, c := range cases {
		if got := Target(filepath.Join(dir, c.running), asset); got != filepath.Join(dir, c.want) {
			t.Errorf("Target(%s) = %s, want %s", c.running, filepath.Base(got), c.want)
		}
	}
	if got := Target(filepath.Join(dir, "reims-go-v0.2.5-windows-amd64.exe"), "odd.exe"); filepath.Base(got) != "reims-go-v0.2.5-windows-amd64.exe" {
		t.Errorf("an asset without a release name must not rename, got %s", filepath.Base(got))
	}
}

func TestSwapRenamesReleaseFile(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go-v0.2.5-windows-amd64.exe")
	newExe := filepath.Join(t.TempDir(), "reims-go-v0.2.6-windows-amd64.exe")
	write(t, exe, "v0.2.5")
	write(t, newExe, "v0.2.6")
	target := Target(exe, filepath.Base(newExe))
	write(t, target, "previous v0.2.6 download")

	if _, err := install(exe, target, newExe, false, func() (bool, error) {
		Cleanup(exe)
		return startOK()
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, target); got != "v0.2.6" {
		t.Fatalf("new name holds %q", got)
	}
	if _, err := os.Stat(exe); !os.IsNotExist(err) {
		t.Fatal("the old release name must be gone, not left beside the new one")
	}
	if got := read(t, exe+".old"); got != "v0.2.5" {
		t.Fatalf("old build moved aside = %q", got)
	}

	// The new version's first start removes the old release's .old file.
	Cleanup(target)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatal("Cleanup must remove the earlier release's .old file")
	}
	if got := read(t, target); got != "v0.2.6" {
		t.Fatal("Cleanup must not touch the running executable")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("unexpected files after cleanup: %v, %v", files, err)
	}
}

func TestSwapKeepOldAndCleanupStaging(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go.exe")
	newExe := filepath.Join(t.TempDir(), "reims-go-v0.2.9-dev-abc1234-windows-amd64.exe")
	write(t, exe, "current dev-1")
	write(t, exe+".old", "stable backup")
	write(t, newExe, "new dev-2")

	if _, err := install(exe, exe, newExe, true, startOK); err != nil {
		t.Fatal(err)
	}
	if got := read(t, exe); got != "new dev-2" {
		t.Fatalf("exe = %q, want new dev-2", got)
	}
	if got := read(t, exe+".old"); got != "stable backup" {
		t.Fatalf("existing .old backup must be preserved when keepOld=true, got %q", got)
	}
	matches, err := filepath.Glob(exe + ".old-*")
	if err != nil || len(matches) != 1 || read(t, matches[0]) != "current dev-1" {
		t.Fatalf("expected timestamped backup of current dev-1, got %v", matches)
	}

	write(t, exe+".new", "aborted stage")
	CleanupStaging(exe)
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatal("CleanupStaging must remove .new")
	}
	if _, err := os.Stat(exe + ".old"); err != nil {
		t.Fatal("CleanupStaging must not remove .old")
	}
	if _, err := os.Stat(matches[0]); err != nil {
		t.Fatal("CleanupStaging must not remove timestamped .old-*")
	}
}

// startOK models the commit point after successful process creation.
func startOK() (bool, error) { return true, nil }

func TestInstallStartFailureRestoresLayout(t *testing.T) {
	const release = "reims-go-v1.1.0-windows-amd64.exe"
	for _, tc := range []struct {
		name, running  string
		occupied, keep bool
	}{
		{"fixed", "portable.exe", false, false},
		{"versioned", "reims-go-v1.0.0-windows-amd64.exe", false, true},
		{"occupied", "reims-go-v1.0.0-windows-amd64.exe", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, tc.running)
			target := Target(exe, release)
			download := filepath.Join(t.TempDir(), release)
			write(t, exe, "running")
			write(t, exe+".old", "historical")
			write(t, download, "candidate")
			if tc.occupied {
				write(t, target, "previous target")
			}
			rejected := errors.New("process creation denied")
			started, err := install(exe, target, download, tc.keep, func() (bool, error) {
				if read(t, target) != "candidate" {
					t.Fatal("start did not see the installed candidate")
				}
				return false, rejected
			})
			if started || !errors.Is(err, rejected) {
				t.Fatalf("started=%v err=%v", started, err)
			}
			if read(t, exe) != "running" || read(t, exe+".old") != "historical" || read(t, download) != "candidate" {
				t.Fatal("rollback changed original bytes")
			}
			wantEntries := 2
			if tc.occupied {
				wantEntries++
				if read(t, target) != "previous target" {
					t.Fatal("pre-existing target was lost")
				}
			} else if target != exe {
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected target after rollback: %v", err)
				}
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != wantEntries {
				t.Fatalf("unexpected files after rollback: %v, %v", files, err)
			}
			if started, err := install(exe, target, download, tc.keep, startOK); !started || err != nil || read(t, target) != "candidate" {
				t.Fatalf("retry: started=%v err=%v", started, err)
			}
			if tc.occupied {
				matches, err := filepath.Glob(target + ".old-*")
				if err != nil || len(matches) != 0 || read(t, exe+".old") != "running" {
					t.Fatalf("retry left unexpected backups: %v, %v", matches, err)
				}
			}
		})
	}
}

func TestInstallReportsRestoreFailure(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, download, "candidate")
	rejected := errors.New("start failed")
	started, err := install(exe, exe, download, true, func() (bool, error) {
		if err := os.Remove(exe); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(exe, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(exe, "block-restore"), "keep")
		return false, rejected
	})
	var renameErr *os.LinkError
	if started || !errors.Is(err, rejected) || !errors.As(err, &renameErr) ||
		!strings.HasPrefix(renameErr.Old, exe+rollbackSuffix) || renameErr.New != exe || !strings.Contains(err.Error(), renameErr.Old) {
		t.Fatalf("missing launch or restoration detail: started=%v err=%v", started, err)
	}
	if read(t, renameErr.Old) != "running" {
		t.Fatal("lost recovery copy")
	}
}

func TestInstallReportsBothVersionedRestoreFailures(t *testing.T) {
	const release = "reims-go-v1.1.0-windows-amd64.exe"
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go-v1.0.0-windows-amd64.exe")
	target := Target(exe, release)
	download := filepath.Join(t.TempDir(), release)
	write(t, exe, "running")
	write(t, target, "previous target")
	write(t, download, "candidate")
	rejected := errors.New("start failed")
	started, err := install(exe, target, download, false, func() (bool, error) {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{exe, target} {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(path, "block-restore"), "keep")
		}
		return false, rejected
	})
	previous, globErr := filepath.Glob(target + rollbackSuffix + "*")
	if globErr != nil || len(previous) != 1 {
		t.Fatalf("previous target backup: %v, %v", previous, globErr)
	}
	running, globErr := filepath.Glob(exe + rollbackSuffix + "*")
	if globErr != nil || len(running) != 1 {
		t.Fatalf("running executable backup: %v, %v", running, globErr)
	}
	if started || !errors.Is(err, rejected) ||
		!strings.Contains(err.Error(), "restore "+target+" from "+previous[0]) ||
		!strings.Contains(err.Error(), "restore "+exe+" from "+running[0]) {
		t.Fatalf("missing launch or restoration detail: started=%v err=%v", started, err)
	}
	if read(t, running[0]) != "running" || read(t, previous[0]) != "previous target" {
		t.Fatal("lost recovery copies")
	}
}

func TestInstallKeepsFailedTargetRestoreBackupAfterCleanup(t *testing.T) {
	const release = "reims-go-v1.1.0-windows-amd64.exe"
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go-v1.0.0-windows-amd64.exe")
	target := Target(exe, release)
	download := filepath.Join(t.TempDir(), release)
	write(t, exe, "running")
	write(t, target, "previous target")
	write(t, download, "candidate")
	rejected := errors.New("start failed")
	started, err := install(exe, target, download, false, func() (bool, error) {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(target, "block-restore"), "keep")
		return false, rejected
	})
	var restoreErr *os.LinkError
	if started || !errors.Is(err, rejected) || !errors.As(err, &restoreErr) || restoreErr.New != target ||
		!strings.Contains(err.Error(), "restore "+target+" from "+restoreErr.Old) {
		t.Fatalf("missing target restoration detail: started=%v err=%v", started, err)
	}
	if read(t, exe) != "running" {
		t.Fatal("running executable was not restored")
	}
	Cleanup(exe)
	if got := read(t, restoreErr.Old); got != "previous target" {
		t.Fatalf("recovery copy after startup cleanup = %q", got)
	}
}

func TestInstallLeavesNewStagingFileWrittenAfterMove(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, download, "candidate")
	started, err := install(exe, exe, download, false, func() (bool, error) {
		write(t, exe+".new", "another update")
		return startOK()
	})
	if !started || err != nil {
		t.Fatalf("started=%v err=%v", started, err)
	}
	if got := read(t, exe+".new"); got != "another update" {
		t.Fatalf("replacement staging file = %q", got)
	}
}

func TestInstallLeavesExistingStagingFile(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, exe+".new", "another update")
	write(t, download, "candidate")
	started, err := install(exe, exe, download, false, startOK)
	if !started || err != nil {
		t.Fatalf("install blocked by pre-existing staging file: started=%v err=%v", started, err)
	}
	if got := read(t, exe); got != "candidate" {
		t.Fatalf("exe = %q, want candidate", got)
	}
	if got := read(t, exe+".new"); got != "another update" {
		t.Fatalf("existing staging file = %q", got)
	}
}

func TestCleanupPreservesRollbackMatchingOldGlobAndClearsVersionedStaging(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "reims-go-v1.1.0-windows-amd64.exe")
	write(t, exe, "running")
	recovery := filepath.Join(dir, "reims-go-v1.0.0-windows-amd64.exe.old.exe"+rollbackSuffix+"123")
	write(t, recovery, "recovery copy")
	abandonedTargetStage := filepath.Join(dir, "reims-go-v1.2.0-windows-amd64.exe.new-987654")
	write(t, abandonedTargetStage, "abandoned stage")

	Cleanup(exe)

	if got := read(t, recovery); got != "recovery copy" {
		t.Fatalf("recovery copy deleted or modified: %q", got)
	}
	if _, err := os.Lstat(abandonedTargetStage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned versioned staging remained: %v", err)
	}
}

func TestCleanupHandlesGlobMetacharactersInExecutableDir(t *testing.T) {
	root := t.TempDir()
	bracketDir := filepath.Join(root, "Reims [1]")
	siblingDir := filepath.Join(root, "Reims 1")
	if err := os.MkdirAll(bracketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bracketDir, "portable.exe")
	write(t, exe, "running")
	write(t, exe+".new-987654", "abandoned stage")
	write(t, exe+".old", "old backup")
	siblingStage := filepath.Join(siblingDir, "portable.exe.new-987654")
	siblingOld := filepath.Join(siblingDir, "portable.exe.old")
	write(t, siblingStage, "other install stage")
	write(t, siblingOld, "other install old")

	Cleanup(exe)

	for _, gone := range []string{exe + ".new-987654", exe + ".old"} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be removed, got %v", gone, err)
		}
	}
	if got := read(t, siblingStage); got != "other install stage" {
		t.Fatalf("sibling stage modified: %q", got)
	}
	if got := read(t, siblingOld); got != "other install old" {
		t.Fatalf("sibling old modified: %q", got)
	}
}

func TestCleanupDoesNotUnicodeFoldDistinctCustomExecutableNames(t *testing.T) {
	dir := t.TempDir()
	exeASCII := filepath.Join(dir, "portableK.exe")
	exeKelvin := filepath.Join(dir, "portable\u212a.exe")
	write(t, exeASCII, "ascii running")
	// Case-folding volumes may alias both names. Exercise the two
	// cleanup passes sequentially so the second fixture cannot overwrite the first.
	write(t, exeASCII+".old", "ascii old")
	Cleanup(exeASCII)
	if _, err := os.Lstat(exeASCII + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected own .old to be removed, got %v", err)
	}
	write(t, exeKelvin, "kelvin running")
	write(t, exeKelvin+".old", "kelvin old")
	write(t, exeKelvin+".new-1", "kelvin stage")
	kelvinPendingBackup := exeKelvin + rollbackSuffix + "123"
	kelvinPendingMarker := kelvinPendingBackup + pendingRunningSuffix
	write(t, kelvinPendingBackup, "kelvin pending backup")
	write(t, kelvinPendingMarker, "")

	Cleanup(exeASCII)
	if got := read(t, exeKelvin+".old"); got != "kelvin old" {
		t.Fatalf("distinct executable .old deleted or modified: %q", got)
	}
	if got := read(t, exeKelvin+".new-1"); got != "kelvin stage" {
		t.Fatalf("distinct executable .new deleted or modified: %q", got)
	}
	if got := read(t, kelvinPendingBackup); got != "kelvin pending backup" {
		t.Fatalf("distinct executable pending backup deleted or modified: %q", got)
	}
	if _, err := os.Lstat(kelvinPendingMarker); err != nil {
		t.Fatalf("distinct executable pending marker removed: %v", err)
	}
}

func TestCleanupHandlesCustomExecutableContainingRollbackSubstring(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "portable.rollback-build.exe")
	write(t, exe, "running")
	write(t, exe+".new", "legacy stage")
	write(t, exe+".new-987654", "unique stage")
	write(t, exe+".old", "old backup")
	write(t, exe+".old-123", "archived backup")
	recovery := exe + rollbackSuffix + "456"
	write(t, recovery, "recovery copy")
	neighbor := exe + ".new-preview.exe"
	write(t, neighbor, "neighbor executable")

	Cleanup(exe)

	for _, gone := range []string{exe + ".new", exe + ".new-987654", exe + ".old", exe + ".old-123"} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be removed, got %v", gone, err)
		}
	}
	if got := read(t, recovery); got != "recovery copy" {
		t.Fatalf("recovery copy deleted or modified: %q", got)
	}
	if got := read(t, neighbor); got != "neighbor executable" {
		t.Fatalf("neighbor executable deleted or modified: %q", got)
	}
}

func TestInstallKeepsStartedReplacementOnReleaseError(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "portable.exe")
	download := filepath.Join(t.TempDir(), "candidate.exe")
	write(t, exe, "running")
	write(t, download, "candidate")
	releaseErr := errors.New("release handle failed")
	started, err := install(exe, exe, download, false, func() (bool, error) {
		return true, releaseErr
	})
	if !started || !errors.Is(err, releaseErr) || read(t, exe) != "candidate" || read(t, exe+".old") != "running" {
		t.Fatalf("post-start error rolled back: started=%v err=%v", started, err)
	}
}

// Exercise the production Windows launcher with an image CreateProcess rejects.
func TestInstallInvalidWindowsImage(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows process creation")
	}
	for _, name := range []string{"portable.exe", "reims-go-v1.0.0-windows-amd64.exe"} {
		t.Run(name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), name)
			candidate := filepath.Join(t.TempDir(), "reims-go-v1.1.0-windows-amd64.exe")
			target := Target(exe, filepath.Base(candidate))
			write(t, exe, "original")
			write(t, candidate, "invalid PE image")
			started, err := Install(exe, target, candidate, false, nil)
			var startErr *os.PathError
			if started || !errors.As(err, &startErr) || startErr.Path != target || read(t, exe) != "original" {
				t.Fatalf("started=%v err=%v", started, err)
			}
			if target != exe {
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected candidate after rollback: %v", err)
				}
			}
		})
	}
}
