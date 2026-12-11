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

const (
	replaceBackupSuffix         = ".replace.tmp"
	runtimeStagingMarkerSuffix  = ".reims-staging"
	runtimeStagingMarkerContent = "reims-go-runtime-staging\n"
)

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
	if err := recoverReplacementsInDir(runtimesDir, "", false); err != nil {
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
		if isIdentifiedBackupEntry(runtimesDir, name, "") || isOrphanRemoveStagingEntry(runtimesDir, name) || isOrphanStagingMarkerEntry(runtimesDir, name) {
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
			if isIdentifiedBackupEntry(sub, child.Name(), name) || isOrphanRemoveStagingEntry(sub, child.Name()) || isOrphanStagingMarkerEntry(sub, child.Name()) {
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

func stageRuntimeDir(src, tag string) (staging, marker string, err error) {
	basePath := strings.TrimSuffix(src, replaceBackupSuffix)
	for attempt := 0; attempt < 8; attempt++ {
		staging = fmt.Sprintf("%s.%s-%d.tmp", basePath, tag, time.Now().UnixNano()+int64(attempt))
		marker = staging + runtimeStagingMarkerSuffix
		f, ferr := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(ferr, os.ErrExist) {
			continue
		}
		if ferr != nil {
			return "", "", ferr
		}
		_, werr := f.WriteString(runtimeStagingMarkerContent)
		cerr := f.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(marker)
			if werr != nil {
				return "", "", werr
			}
			return "", "", cerr
		}
		if rerr := renameRuntimeDir(src, staging); rerr != nil {
			_ = os.Remove(marker)
			return "", "", rerr
		}
		return staging, marker, nil
	}
	return "", "", fmt.Errorf("create runtime staging marker for %s: %w", src, os.ErrExist)
}

func rollbackStagedRuntimeDir(staging, marker, orig string) error {
	if err := renameRuntimeDir(staging, orig); err != nil {
		return err
	}
	_ = os.Remove(marker)
	return nil
}

func cleanupStagedRuntimeDir(staging, marker string) error {
	if err := os.RemoveAll(staging); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(marker)
	return nil
}

func isOrphanStagingDirName(name string) bool {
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
		if allDigits {
			return true
		}
	}
	return false
}

func hasValidStagingMarker(stagingPath string) bool {
	markerPath := stagingPath + runtimeStagingMarkerSuffix
	info, err := os.Lstat(markerPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(runtimeStagingMarkerContent)) {
		return false
	}
	raw, err := os.ReadFile(markerPath)
	return err == nil && string(raw) == runtimeStagingMarkerContent
}

func isOrphanRemoveStagingEntry(parent, name string) bool {
	if !isOrphanStagingDirName(name) {
		return false
	}
	p := filepath.Join(parent, name)
	info, err := os.Lstat(p)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return hasValidStagingMarker(p)
}

func isOrphanStagingMarkerEntry(parent, name string) bool {
	if !strings.HasSuffix(name, runtimeStagingMarkerSuffix) {
		return false
	}
	dirName := strings.TrimSuffix(name, runtimeStagingMarkerSuffix)
	if !isOrphanStagingDirName(dirName) {
		return false
	}
	stagingPath := filepath.Join(parent, dirName)
	if !hasValidStagingMarker(stagingPath) {
		return false
	}
	_, err := os.Lstat(stagingPath)
	return errors.Is(err, os.ErrNotExist)
}

func isIdentifiedBackupEntry(parent, name, subdirKind string) bool {
	if !strings.HasSuffix(name, replaceBackupSuffix) {
		return false
	}
	base := strings.TrimSuffix(name, replaceBackupSuffix)
	if !isSafeRuntimeSegment(base) {
		return false
	}
	m, ok := validateRuntimeDirForIdentity(filepath.Join(parent, name), base, subdirKind)
	if !ok {
		return false
	}
	_, mKind := manifestIdentity(m, base, subdirKind)
	return isSafeRuntimeSegment(mKind)
}

// manifestIdentity resolves a manifest's commit and kind using the exact rules
// List uses: an empty commit falls back to dirCommit, and a literally empty
// kind inside a kind subdirectory falls back to subdirKind.
func manifestIdentity(m Manifest, dirCommit, subdirKind string) (commit, kind string) {
	commit = m.Commit
	if commit == "" {
		commit = dirCommit
	}
	kind = m.EffectiveKind()
	if subdirKind != "" && m.Kind == "" {
		kind = subdirKind
	}
	return commit, kind
}

func hasNonRelocatableManifestSymlink(dir string) bool {
	mPath := filepath.Join(dir, "manifest.json")
	info, err := os.Lstat(mPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	// os.Root resolves manifest.json and every intermediate symlink strictly
	// beneath dir at every step, rejecting absolute links and relative links
	// that escape and re-enter the runtime (e.g. "../release/meta/manifest.json").
	root, err := os.OpenRoot(dir)
	if err != nil {
		return true
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open("manifest.json")
	if err != nil {
		return true
	}
	st, serr := f.Stat()
	_ = f.Close()
	return serr != nil || !st.Mode().IsRegular()
}

func readRegularRuntimeManifest(dir string) (Manifest, bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Manifest{}, false
	}
	mPath := filepath.Join(dir, "manifest.json")
	mInfo, err := os.Lstat(mPath)
	if err != nil {
		return Manifest{}, false
	}
	if mInfo.Mode()&os.ModeSymlink != 0 {
		if hasNonRelocatableManifestSymlink(dir) {
			return Manifest{}, false
		}
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return Manifest{}, false
		}
		resolved, err := resolveContainedPath(realDir, "manifest.json")
		if err != nil {
			return Manifest{}, false
		}
		rInfo, err := os.Lstat(resolved)
		if err != nil || !rInfo.Mode().IsRegular() {
			return Manifest{}, false
		}
		mPath = resolved
	} else if !mInfo.Mode().IsRegular() {
		return Manifest{}, false
	}
	m, err := readManifest(mPath)
	if err != nil {
		return Manifest{}, false
	}
	return m, true
}

func validateRuntimeDirForIdentity(dir, commit, subdirKind string) (Manifest, bool) {
	m, ok := readRegularRuntimeManifest(dir)
	if !ok {
		return Manifest{}, false
	}
	mCommit, _ := manifestIdentity(m, commit, subdirKind)
	if mCommit != commit {
		return Manifest{}, false
	}
	return m, true
}

func isValidActivatedRuntimeDir(dir, commit, subdirKind string) (Manifest, bool) {
	m, ok := validateRuntimeDirForIdentity(dir, commit, subdirKind)
	if !ok {
		return Manifest{}, false
	}
	snap := DefaultKindRegistry().Snapshot()
	_, kind := manifestIdentity(m, commit, subdirKind)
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

func recoverReplacementsInDir(parent, subdirKind string, ignoreReadDirErr bool) error {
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
			if rmErr := cleanupStagedRuntimeDir(orphan, orphan+runtimeStagingMarkerSuffix); rmErr != nil {
				errs = append(errs, fmt.Errorf("clean orphaned runtime staging %s: %w", orphan, rmErr))
			}
			continue
		}
		if isOrphanStagingMarkerEntry(parent, name) {
			marker := filepath.Join(parent, name)
			if rmErr := os.Remove(marker); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("clean orphaned runtime staging marker %s: %w", marker, rmErr))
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
		backupManifest, ok := validateRuntimeDirForIdentity(backupDir, base, subdirKind)
		if !ok {
			continue
		}
		_, backupKind := manifestIdentity(backupManifest, base, subdirKind)
		if !isSafeRuntimeSegment(backupKind) {
			continue
		}
		finalDir := filepath.Join(parent, base)
		if _, err := os.Lstat(finalDir); err == nil {
			finalManifest, validFinal := isValidActivatedRuntimeDir(finalDir, base, subdirKind)
			_, finalKind := manifestIdentity(finalManifest, base, subdirKind)
			if !validFinal || !strings.EqualFold(finalKind, backupKind) {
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
	subdirKind := ""
	if hasKind && !strings.EqualFold(kind, DefaultKind) {
		subdirKind = kind
	}
	targetDir := filepath.Join(parentDir, commit)
	backupDir := targetDir + replaceBackupSuffix
	bm, ok := validateRuntimeDirForIdentity(backupDir, commit, subdirKind)
	if !ok {
		return nil, false, nil
	}
	_, effKind := manifestIdentity(bm, commit, subdirKind)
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
		// Apply List's exact identity rules so an active runtime under another
		// kind or commit can never be removed through this ambiguous path.
		tCommit, tKind := manifestIdentity(tm, commit, subdirKind)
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
	// Stage backup out of the .replace.tmp recovery namespace BEFORE staging
	// targetDir so a crash between the two renames can never resurrect it.
	backupStage, backupMarker, err := stageRuntimeDir(backupDir, "backup")
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrRuntimeInUse, err)
	}
	targetStage, targetMarker, err := stageRuntimeDir(targetDir, "remove")
	if err != nil {
		rbErr := rollbackStagedRuntimeDir(backupStage, backupMarker, backupDir)
		return nil, true, errors.Join(fmt.Errorf("%w: %v", ErrRuntimeInUse, err), rbErr)
	}
	if err := cleanupStagedRuntimeDir(targetStage, targetMarker); err != nil {
		rb1 := rollbackStagedRuntimeDir(targetStage, targetMarker, targetDir)
		rb2 := rollbackStagedRuntimeDir(backupStage, backupMarker, backupDir)
		return nil, true, errors.Join(fmt.Errorf("%w: %v", ErrRuntimeInUse, err), rb1, rb2)
	}
	if err := cleanupStagedRuntimeDir(backupStage, backupMarker); err != nil {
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
