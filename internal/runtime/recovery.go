package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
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
	var errs []error
	if err := recoverReplacementsInDir(runtimesDir, DefaultKind, false); err != nil {
		errs = append(errs, err)
	}
	entries, err := os.ReadDir(runtimesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(errs...)
		}
		errs = append(errs, err)
		return errors.Join(errs...)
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
		if err := recoverReplacementsInDir(sub, name, true); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
		if isIdentifiedBackupEntry(runtimesDir, name, DefaultKind) || isOrphanRemoveStagingEntry(runtimesDir, name) {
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
			if isIdentifiedBackupEntry(sub, child.Name(), name) || isOrphanRemoveStagingEntry(sub, child.Name()) {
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

// isSafeRuntimeSegment guards filepath.Join + os.RemoveAll against manifest
// path traversal, Windows trailing-dot/device-name aliasing, and temporary backup suffixes.
func isSafeRuntimeSegment(s string) bool {
	if len(s) == 0 || len(s) > 64 || s == "." || strings.Contains(s, "..") || strings.HasSuffix(s, ".") {
		return false
	}
	if strings.HasSuffix(strings.ToLower(s), ".tmp") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	stem, _, _ := strings.Cut(s, ".")
	if isWindowsReservedDeviceName(stem) {
		return false
	}
	return true
}

func isWindowsReservedDeviceName(name string) bool {
	switch strings.ToUpper(name) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func isOrphanRemoveStagingEntry(parent, name string) bool {
	if !strings.HasSuffix(name, ".tmp") {
		return false
	}
	trimmed := strings.TrimSuffix(name, ".tmp")
	for _, marker := range []string{".remove-", ".backup-", ".broken-"} {
		idx := strings.LastIndex(trimmed, marker)
		if idx <= 0 {
			continue
		}
		base, stamp := trimmed[:idx], trimmed[idx+len(marker):]
		if !isSafeRuntimeSegment(base) || len(stamp) == 0 {
			continue
		}
		allDigits := true
		for i := 0; i < len(stamp); i++ {
			if stamp[i] < '0' || stamp[i] > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			continue
		}
		info, err := os.Lstat(filepath.Join(parent, name))
		return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
	}
	return false
}

func isIdentifiedBackupEntry(parent, name, expectedKind string) bool {
	if !strings.HasSuffix(name, replaceBackupSuffix) {
		return false
	}
	base := strings.TrimSuffix(name, replaceBackupSuffix)
	if !isSafeRuntimeSegment(base) {
		return false
	}
	m, ok := validateRuntimeDirForCommit(filepath.Join(parent, name), base)
	return ok && strings.EqualFold(m.EffectiveKind(), expectedKind)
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
	if !spec.Builtin && kind != StambhaKind && !registered {
		// Plugin kind requirements are not loaded yet (e.g. during startup
		// recovery); defer deleting backups until the kind can be validated.
		return Manifest{}, false
	}
	if err := validateKindRequiredFiles(dir, spec, registered); err != nil {
		return Manifest{}, false
	}
	return m, true
}

func recoverReplacementsInDir(parent, expectedKind string, ignoreReadDirErr bool) error {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || ignoreReadDirErr {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if isOrphanRemoveStagingEntry(parent, name) {
			orphan := filepath.Join(parent, name)
			if rmErr := os.RemoveAll(orphan); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("clean orphaned runtime staging %s: %w", orphan, rmErr))
			}
			continue
		}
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
			errs = append(errs, fmt.Errorf("inspect runtime backup %s: %w", backupDir, err))
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		backupManifest, ok := validateRuntimeDirForCommit(backupDir, base)
		if !ok || !strings.EqualFold(backupManifest.EffectiveKind(), expectedKind) {
			continue
		}
		finalDir := filepath.Join(parent, base)
		if _, err := os.Lstat(finalDir); err == nil {
			finalManifest, validFinal := isValidActivatedRuntimeDir(finalDir, base)
			if !validFinal || finalManifest.EffectiveKind() != backupManifest.EffectiveKind() {
				errs = append(errs, fmt.Errorf("%w for %s: target %s is not a valid activated runtime; preserving backup %s", ErrAmbiguousReplacement, base, finalDir, backupDir))
				continue
			}
			if rmErr := os.RemoveAll(backupDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("clean stale runtime backup %s: %w", backupDir, rmErr))
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if renErr := renameRuntimeDir(backupDir, finalDir); renErr != nil {
				errs = append(errs, fmt.Errorf("restore interrupted runtime backup %s: %w", backupDir, renErr))
			}
		} else {
			errs = append(errs, fmt.Errorf("inspect runtime target %s: %w", finalDir, err))
		}
	}
	return errors.Join(errs...)
}

// removeAmbiguousRuntime handles removing a damaged runtime directory whose
// manifest is unreadable (so List omits it) while its .replace.tmp backup
// identifies the commit. Caller holds the runtime directory lock.
func removeAmbiguousRuntime(cfg, current *config.Config, want string) (*Installed, bool, error) {
	kind, commit, hasKind := strings.Cut(want, "/")
	if !hasKind {
		commit = want
		kind = DefaultKind
	}
	if !isSafeRuntimeSegment(commit) || (hasKind && !isSafeRuntimeSegment(kind)) {
		return nil, false, nil
	}
	realRoot, err := filepath.EvalSymlinks(cfg.RuntimesDir())
	if err != nil {
		return nil, false, nil
	}
	parentDir := cfg.RuntimesDir()
	if hasKind && !strings.EqualFold(kind, DefaultKind) {
		parentDir = filepath.Join(cfg.RuntimesDir(), kind)
		pInfo, pErr := os.Lstat(parentDir)
		if pErr != nil || !pInfo.IsDir() || pInfo.Mode()&os.ModeSymlink != 0 {
			return nil, false, nil
		}
		realParent, rpErr := filepath.EvalSymlinks(parentDir)
		if rpErr != nil {
			return nil, false, nil
		}
		rel, rErr := filepath.Rel(realRoot, realParent)
		if rErr != nil || !filepath.IsLocal(rel) || rel == "." {
			return nil, false, nil
		}
	}
	targetDir := filepath.Join(parentDir, commit)
	backupDir := targetDir + replaceBackupSuffix
	bm, ok := validateRuntimeDirForCommit(backupDir, commit)
	if !ok {
		return nil, false, nil
	}
	effKind := bm.EffectiveKind()
	if hasKind {
		if !strings.EqualFold(effKind, kind) {
			return nil, false, nil
		}
	} else if effKind != DefaultKind {
		return nil, false, nil
	}
	tInfo, tErr := os.Lstat(targetDir)
	if tErr != nil || !tInfo.IsDir() || tInfo.Mode()&os.ModeSymlink != 0 {
		return nil, false, nil
	}
	if tm, merr := readManifest(filepath.Join(targetDir, "manifest.json")); merr == nil {
		// Apply List's identity rules (empty commit defaults to dir name;
		// empty kind in a kind subdir defaults to the subdir name) so an
		// active runtime whose manifest omits commit is never deleted here.
		tCommit := strings.TrimSpace(tm.Commit)
		if tCommit == "" {
			tCommit = commit
		}
		tKind := tm.EffectiveKind()
		if hasKind && !strings.EqualFold(kind, DefaultKind) && strings.TrimSpace(tm.Kind) == "" {
			tKind = kind
		}
		if tCommit != commit || !strings.EqualFold(tKind, effKind) {
			return nil, false, nil
		}
	}
	realBackup, rbErr := filepath.EvalSymlinks(backupDir)
	if rbErr != nil {
		return nil, false, nil
	}
	if rel, rErr := filepath.Rel(realRoot, realBackup); rErr != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, false, nil
	}
	realTarget, rtErr := filepath.EvalSymlinks(targetDir)
	if rtErr != nil {
		return nil, false, nil
	}
	if rel, rErr := filepath.Rel(realRoot, realTarget); rErr != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, false, nil
	}

	selected := strings.TrimPrefix(current.ActiveRuntime, DefaultKind+"/")
	multiState, err := LoadMultiKindState(current)
	if err != nil {
		return nil, true, err
	}
	kindSelected := multiState.ActiveForKind(effKind)
	if (kindSelected != "" && (kindSelected == commit || kindSelected == effKind+"/"+commit)) ||
		(effKind == DefaultKind && (selected == commit || selected == commit+wire2Suffix)) {
		return nil, true, fmt.Errorf("%w: %s", ErrRemoveActive, commit)
	}
	stamp := time.Now().UnixNano()
	targetStage := fmt.Sprintf("%s.remove-%d.tmp", targetDir, stamp)
	backupStage := fmt.Sprintf("%s.backup-%d.tmp", targetDir, stamp)
	// Stage backup out of the .replace.tmp recovery namespace BEFORE staging
	// targetDir so a crash between the two renames can never resurrect it.
	if err := renameRuntimeDir(backupDir, backupStage); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrRuntimeInUse, err)
	}
	if err := renameRuntimeDir(targetDir, targetStage); err != nil {
		rbErr := renameRuntimeDir(backupStage, backupDir)
		return nil, true, errors.Join(fmt.Errorf("%w: %v", ErrRuntimeInUse, err), rbErr)
	}
	if err := os.RemoveAll(targetStage); err != nil {
		rb1 := renameRuntimeDir(targetStage, targetDir)
		rb2 := renameRuntimeDir(backupStage, backupDir)
		return nil, true, errors.Join(fmt.Errorf("%w: %v", ErrRuntimeInUse, err), rb1, rb2)
	}
	if err := os.RemoveAll(backupStage); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrRuntimeInUse, err)
	}
	snap := DefaultKindRegistry().Snapshot()
	return &Installed{
		Kind:     effKind,
		Commit:   commit,
		Dir:      targetDir,
		Manifest: bm,
		Spec:     specForKindWith(snap, effKind),
	}, true, nil
}
