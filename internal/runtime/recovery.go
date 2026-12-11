package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const replaceBackupSuffix = ".replace.tmp"

// ErrAmbiguousReplacement indicates that a runtime backup directory exists
// alongside a non-valid or mismatched target entry. Recovery preserves both
// entries rather than deleting the only usable runtime copy.
var ErrAmbiguousReplacement = errors.New("ambiguous runtime replacement")

// RecoverReplacements restores any interrupted ".replace.tmp" runtime backup
// directories (or cleans stale backups whose replacement already activated).
// It performs a lock-free pre-scan so clean directories neither acquire locks
// nor touch the filesystem. Unreadable or symlinked/junctioned kind
// subdirectories are skipped cleanly (matching List) so existing user layouts
// are never disrupted.
func RecoverReplacements(runtimesDir string) error {
	pending, err := hasPendingReplacementBackups(runtimesDir)
	if err != nil || !pending {
		return err
	}
	release, err := lockRuntimeDirectories(runtimesDir)
	if err != nil {
		return err
	}
	defer release()
	return RecoverReplacementsLocked(runtimesDir)
}

// RecoverReplacementsLocked finishes any interrupted runtime directory
// replacements while the caller already holds the runtime directory lock.
func RecoverReplacementsLocked(runtimesDir string) error {
	if _, err := os.Stat(runtimesDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := recoverReplacementsInDir(runtimesDir, false); err != nil {
		return err
	}
	entries, err := os.ReadDir(runtimesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if shouldSkipKindScanEntry(name, entry) {
			continue
		}
		sub := filepath.Join(runtimesDir, name)
		info, err := os.Lstat(sub)
		if err != nil {
			continue
		}
		// Never traverse symlinked/junctioned kind directories during automatic
		// recovery; matches List's safety posture for custom user layouts.
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if _, err := os.Lstat(filepath.Join(sub, "manifest.json")); err == nil {
			// Default-kind runtime directory, not an external kind container.
			continue
		}
		if err := recoverReplacementsInDir(sub, true); err != nil {
			return err
		}
	}
	return nil
}

func hasPendingReplacementBackups(runtimesDir string) (bool, error) {
	entries, err := os.ReadDir(runtimesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if isIdentifiedBackupEntry(runtimesDir, name) {
			return true, nil
		}
		if shouldSkipKindScanEntry(name, entry) {
			continue
		}
		sub := filepath.Join(runtimesDir, name)
		info, err := os.Lstat(sub)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if _, err := os.Lstat(filepath.Join(sub, "manifest.json")); err == nil {
			continue
		}
		children, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, child := range children {
			if isIdentifiedBackupEntry(sub, child.Name()) {
				return true, nil
			}
		}
	}
	return false, nil
}

func shouldSkipKindScanEntry(name string, entry os.DirEntry) bool {
	if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
		return true
	}
	low := strings.ToLower(name)
	return strings.HasPrefix(name, ".") || strings.HasSuffix(low, ".tmp")
}

func isIdentifiedBackupEntry(parent, name string) bool {
	if !strings.HasSuffix(name, replaceBackupSuffix) {
		return false
	}
	base := strings.TrimSuffix(name, replaceBackupSuffix)
	if !isSafeRuntimeSegment(base) {
		return false
	}
	_, ok := validateRuntimeDirForCommit(filepath.Join(parent, name), base)
	return ok
}

func hasValidRuntimeManifest(dir string) (Manifest, bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Manifest{}, false
	}
	mPath := filepath.Join(dir, "manifest.json")
	mInfo, err := os.Lstat(mPath)
	if err != nil || !mInfo.Mode().IsRegular() {
		return Manifest{}, false
	}
	m, err := readManifest(mPath)
	if err != nil || strings.TrimSpace(m.Commit) == "" {
		return Manifest{}, false
	}
	return m, true
}

func validateRuntimeDirForCommit(dir, commit string) (Manifest, bool) {
	m, ok := hasValidRuntimeManifest(dir)
	if !ok || m.Commit != commit {
		return Manifest{}, false
	}
	return m, true
}

func isValidActivatedRuntimeDir(dir, commit string) (Manifest, bool) {
	m, ok := validateRuntimeDirForCommit(dir, commit)
	if !ok {
		return Manifest{}, false
	}
	snap := DefaultKindRegistry().Snapshot()
	kind := m.EffectiveKind()
	_, registered := snap.Get(kind)
	spec := specForKindWith(snap, kind)
	if spec.Builtin || kind == StambhaKind || registered {
		if err := validateKindRequiredFiles(dir, spec, registered); err != nil {
			return Manifest{}, false
		}
	}
	return m, true
}

func recoverReplacementsInDir(parent string, ignoreReadDirErr bool) error {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || ignoreReadDirErr {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, replaceBackupSuffix) {
			continue
		}
		base := strings.TrimSuffix(name, replaceBackupSuffix)
		if !isSafeRuntimeSegment(base) {
			continue
		}
		backupDir := filepath.Join(parent, name)
		info, err := os.Lstat(backupDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("inspect runtime backup %s: %w", backupDir, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		backupManifest, ok := validateRuntimeDirForCommit(backupDir, base)
		if !ok {
			continue
		}
		finalDir := filepath.Join(parent, base)
		if _, err := os.Lstat(finalDir); err == nil {
			finalManifest, validFinal := isValidActivatedRuntimeDir(finalDir, base)
			if !validFinal || finalManifest.EffectiveKind() != backupManifest.EffectiveKind() {
				return fmt.Errorf("%w for %s: target %s is not a valid activated runtime; preserving backup %s", ErrAmbiguousReplacement, base, finalDir, backupDir)
			}
			if rmErr := os.RemoveAll(backupDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return fmt.Errorf("clean stale runtime backup %s: %w", backupDir, rmErr)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if renErr := renameRuntimeDir(backupDir, finalDir); renErr != nil {
				return fmt.Errorf("restore interrupted runtime backup %s: %w", backupDir, renErr)
			}
		} else {
			return fmt.Errorf("inspect runtime target %s: %w", finalDir, err)
		}
	}
	return nil
}
