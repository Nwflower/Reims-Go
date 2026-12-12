// Package selfupdate backs up the running Windows executable, moves the verified
// update into place, and relaunches with --wait-pid. The new process waits before
// acquiring the single-instance lock.
package selfupdate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// releaseName matches the file name release assets carry, such as
// "reims-go-v0.2.6-windows-amd64.exe", "reims-go-v0.2.9-alpha.1-windows-amd64.exe",
// or "reims-go-v0.2.9-dev-66da194-windows-amd64.exe".
var releaseName = regexp.MustCompile(`(?i)^reims-go-v\d+\.\d+\.\d+(?:-[0-9a-z.-]+)?-windows-amd64\.exe$`)

// Target is where the update goes. A running file that still has a release
// name ("reims-go-v0.2.5-windows-amd64.exe") takes the new release's name, so
// the name keeps telling the version; any other name (say "reims-go.exe") is
// kept, so shortcuts to it keep working.
func Target(exe, assetName string) string {
	if releaseName.MatchString(filepath.Base(exe)) && releaseName.MatchString(assetName) {
		return filepath.Join(filepath.Dir(exe), assetName)
	}
	return exe
}

// ErrDevBuild is returned by Supported for `wails dev` builds, whose
// executable is the developer's build output, not an installed copy.
var ErrDevBuild = errors.New("in-app update is disabled in development builds")

// Supported reports whether this build can update itself.
func Supported() error {
	if devBuild {
		return ErrDevBuild
	}
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return fmt.Errorf("in-app update is only supported on Windows AMD64")
	}
	return nil
}

// Executable returns the running executable's real path.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return exe, nil
}

// Writable reports whether files can be created next to the executable; an
// install under Program Files without elevation can't.
func Writable(dir string) error {
	f, err := os.CreateTemp(dir, ".reims-go-update-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// Install starts the downloaded client. Once started, any returned error is
// diagnostic only: the caller must still exit for --wait-pid.
func Install(exe, target, newExe string, keepOld bool, args []string) (bool, error) {
	return install(exe, target, newExe, keepOld, func() (bool, error) {
		return launch(target, args)
	})
}

const (
	rollbackSuffix       = ".rollback-"
	pendingRunningSuffix = ".retire-running"
	pendingTargetSuffix  = ".retire-target"
)

// moveAside reserves a unique sibling before moving a file onto it.
func moveAside(path string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+rollbackSuffix+"*")
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	if err := os.Rename(path, f.Name()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}

func retiredBackupPath(path, backup string) string {
	return path + ".old-" + strings.TrimPrefix(filepath.Base(backup), filepath.Base(path)+rollbackSuffix)
}

func retireRunningBackup(exe, backup string, keepOld bool) (bool, error) {
	old := exe + ".old"
	if keepOld {
		_, err := os.Lstat(old)
		if err == nil {
			old = retiredBackupPath(exe, backup)
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	err := os.Rename(backup, old)
	if err != nil && !keepOld {
		// A locked historical backup can still be removed by a later startup.
		renameErr := os.Rename(backup, retiredBackupPath(exe, backup))
		return renameErr == nil, errors.Join(err, renameErr)
	}
	return err == nil, err
}

// Only a successful process start can leave a cleanup marker beside a backup.
func markPendingBackup(backup, suffix string) error {
	path := backup + suffix
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return fmt.Errorf("record pending backup cleanup: %w", err)
	}
	return nil
}

func install(exe, target, newExe string, keepOld bool, start func() (bool, error)) (bool, error) {
	return installWithStageWriter(exe, target, newExe, keepOld, writeExecutable, start)
}

func installWithStageWriter(exe, target, newExe string, keepOld bool, writeStage func(string, *os.File) error, start func() (bool, error)) (_ bool, err error) {
	out, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".new-*")
	if err != nil {
		return false, fmt.Errorf("stage new executable: %w", err)
	}
	staged := out.Name()
	_ = out.Chmod(0o755)
	stagePending := true
	defer func() {
		if !stagePending {
			return
		}
		if removeErr := os.Remove(staged); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("clean up staged executable %s: %w", staged, removeErr))
		}
	}()
	writeErr := writeStage(newExe, out)
	if err := errors.Join(writeErr, out.Close()); err != nil {
		return false, fmt.Errorf("stage new executable: %w", err)
	}
	old, err := moveAside(exe)
	if err != nil {
		return false, fmt.Errorf("back up running executable: %w", err)
	}

	// Probe after moving exe: even a case-only alias now has no entry.
	var previous string
	info, err := os.Lstat(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = nil
	case err == nil && info.Mode().IsRegular():
		previous, err = moveAside(target)
	case err == nil:
		err = fmt.Errorf("cannot replace non-regular target %s", target)
	}
	if err == nil {
		err = os.Rename(staged, target)
		stagePending = err != nil
	}
	installed := err == nil
	if installed {
		var started bool
		started, err = start()
		if started {
			if previous != "" {
				if removeErr := os.Remove(previous); removeErr != nil {
					renameErr := os.Rename(previous, retiredBackupPath(target, previous))
					err = errors.Join(err, removeErr, renameErr)
					if renameErr != nil {
						err = errors.Join(err, markPendingBackup(previous, pendingTargetSuffix))
					}
				}
			}
			retired, retireErr := retireRunningBackup(exe, old, keepOld)
			if !retired {
				retireErr = errors.Join(retireErr, markPendingBackup(old, pendingRunningSuffix))
			}
			return true, errors.Join(err, retireErr)
		}
		err = fmt.Errorf("start updated client %s: %w", target, err)
	} else {
		err = fmt.Errorf("install updated client at %s: %w", target, err)
	}
	var rollbackErr error
	if previous != "" {
		if restoreErr := os.Rename(previous, target); restoreErr != nil {
			rollbackErr = fmt.Errorf("restore %s from %s: %w", target, previous, restoreErr)
		}
	} else if installed && target != exe {
		if removeErr := os.Remove(target); removeErr != nil {
			rollbackErr = fmt.Errorf("remove failed update at %s: %w", target, removeErr)
		}
	}
	if restoreErr := os.Rename(old, exe); restoreErr != nil {
		rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore %s from %s: %w", exe, old, restoreErr))
	}
	if rollbackErr != nil {
		return false, errors.Join(err, rollbackErr)
	}
	return false, fmt.Errorf("previous client restored at %s: %w", exe, err)
}

// CleanupStaging clears abandoned staging and finishes pending backup cleanup,
// archiving superseded executables as .old* for alpha/dev channels.
func CleanupStaging(exe string) {
	cleanupStaging(exe, true)
}

func cleanupStaging(exe string, keepOld bool) {
	removeMatchingEntries(filepath.Dir(exe), func(name string) bool {
		return isStagingArtifact(name, filepath.Base(exe))
	})
	finishPendingBackups(exe, keepOld)
}

func removeMatchingEntries(dir string, match func(name string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && match(name) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func isOwnedArtifact(name, base, exactSuffix, prefixSuffix string) bool {
	if name == base {
		return false
	}
	if owner, ok := strings.CutSuffix(name, exactSuffix); ok {
		return owner == base || releaseName.MatchString(owner)
	}
	if idx := strings.LastIndex(name, prefixSuffix); idx > 0 {
		owner, suffix := name[:idx], name[idx+len(prefixSuffix):]
		if !isASCIIDigits(suffix) {
			return false
		}
		return owner == base || releaseName.MatchString(owner)
	}
	return false
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isStagingArtifact(name, base string) bool {
	return isOwnedArtifact(name, base, ".new", ".new-")
}

func isRetiredOldArtifact(name, base string) bool {
	return isOwnedArtifact(name, base, ".old", ".old-")
}

// finishPendingBackups completes the post-start backup handling that a file
// lock deferred. Only backups with a marker written after a successful start
// are touched, so recovery copies left by a failed start always survive.
func finishPendingBackups(exe string, keepOld bool) {
	dir := filepath.Dir(exe)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	base := filepath.Base(exe)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() {
			continue
		}
		var suffix string
		switch {
		case strings.HasSuffix(name, pendingTargetSuffix):
			suffix = pendingTargetSuffix
		case strings.HasSuffix(name, pendingRunningSuffix):
			suffix = pendingRunningSuffix
		default:
			continue
		}
		backupName := strings.TrimSuffix(name, suffix)
		index := strings.LastIndex(backupName, rollbackSuffix)
		if index <= 0 || index+len(rollbackSuffix) >= len(backupName) {
			continue
		}
		owner := backupName[:index]
		if owner != base && !releaseName.MatchString(owner) {
			continue
		}
		backup := filepath.Join(dir, backupName)
		var err error
		if !keepOld {
			err = os.Remove(backup)
		} else if suffix == pendingTargetSuffix {
			err = os.Rename(backup, retiredBackupPath(filepath.Join(dir, owner), backup))
		} else {
			_, err = retireRunningBackup(filepath.Join(dir, owner), backup, true)
		}
		if err == nil || errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// Cleanup removes what Install leaves behind next to exe, including the moved
// aside file of an earlier release name. Files still locked by an exiting
// process are left for the next start.
func Cleanup(exe string) {
	cleanupStaging(exe, false)
	removeMatchingEntries(filepath.Dir(exe), func(name string) bool {
		return isRetiredOldArtifact(name, filepath.Base(exe))
	})
}

func writeExecutable(src string, out *os.File) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
