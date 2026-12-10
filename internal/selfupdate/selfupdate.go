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
	if runtime.GOOS != "windows" {
		return fmt.Errorf("in-app update is only supported on Windows")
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

// Startup cleanup must leave recovery copies alone until the child starts.
const rollbackSuffix = ".rollback-"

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

func retireRunningBackup(exe, backup string, keepOld bool) error {
	old := exe + ".old"
	if keepOld {
		_, err := os.Lstat(old)
		if err == nil {
			return os.Rename(backup, retiredBackupPath(exe, backup))
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	err := os.Rename(backup, old)
	if err != nil && !keepOld {
		// A locked historical backup can still be removed by a later startup.
		return errors.Join(err, os.Rename(backup, retiredBackupPath(exe, backup)))
	}
	return err
}

func install(exe, target, newExe string, keepOld bool, start func() (bool, error)) (bool, error) {
	return installWithStageWriter(exe, target, newExe, keepOld, writeExecutable, start)
}

func installWithStageWriter(exe, target, newExe string, keepOld bool, writeStage func(string, *os.File) error, start func() (bool, error)) (_ bool, err error) {
	staged := target + ".new"
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return false, fmt.Errorf("stage new executable: %w", err)
	}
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
					err = errors.Join(err, removeErr, os.Rename(previous, retiredBackupPath(target, previous)))
				}
			}
			return true, errors.Join(err, retireRunningBackup(exe, old, keepOld))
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

// CleanupStaging removes only an aborted "<exe>.new" staging file, preserving
// any previous "<exe>.old*" backups (used by alpha/dev channels).
func CleanupStaging(exe string) {
	_ = os.Remove(exe + ".new")
}

// Cleanup removes what Install leaves behind next to exe, including the moved
// aside file of an earlier release name. Files still locked by an exiting
// process are left for the next start.
func Cleanup(exe string) {
	_ = os.Remove(exe + ".new")
	dir := filepath.Dir(exe)
	patterns := []string{exe + ".old", exe + ".old-*", filepath.Join(dir, "reims-go-v*-windows-amd64.exe.old*")}
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, p := range matches {
			if p != exe {
				_ = os.Remove(p)
			}
		}
	}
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
