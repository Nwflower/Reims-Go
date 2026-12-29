package reclaim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

const defaultGracefulCloseTimeout = 6 * time.Second

var (
	ErrClosePending = errors.New("graceful close still pending; retry recovery")
	// ErrUnauthorizedRelaunch indicates a journal app path is missing from the
	// independent trusted relaunch manifest or fails hash/reparse verification.
	ErrUnauthorizedRelaunch = errors.New("relaunch image is not in the trusted authorized manifest")
)

// LiveProcessInfo is queried directly from the OS before closing a target app
// so caller-supplied paths, session IDs, or elevation flags are never trusted.
type LiveProcessInfo struct {
	PID             uint32
	CreateTime100ns int64
	ImagePath       string
	TSSessionID     uint32
	UserSID         string
	Elevated        bool
}

// TargetApp describes one user-selected candidate PID for reclamation.
type TargetApp struct {
	PID             uint32
	CreateTime100ns int64
	ImagePath       string
	TSSessionID     uint32
	Elevated        bool
}

// AuthorizedManifest binds normalized real executable paths to their expected
// SHA-256 digests so recovery never executes arbitrary paths from a journal.
type AuthorizedManifest struct {
	Images map[string]string `json:"images"` // normalized real path -> lowercase sha256 hex
}

// IsValidSHA256Hex reports whether s is a non-empty 64-char hex SHA-256 digest.
func IsValidSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// LoadAuthorizedManifest loads a trusted JSON allowlist file from disk,
// rejecting any entry lacking a valid 64-hex SHA-256 digest.
func LoadAuthorizedManifest(path string) (*AuthorizedManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m AuthorizedManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse authorized manifest: %w", err)
	}
	norm := make(map[string]string, len(m.Images))
	for k, v := range m.Images {
		digest := strings.ToLower(strings.TrimSpace(v))
		if !IsValidSHA256Hex(digest) {
			return nil, fmt.Errorf("%w: manifest entry %q lacks valid 64-hex SHA-256 digest", ErrUnauthorizedRelaunch, k)
		}
		norm[journal.NormalizePath(k)] = digest
	}
	m.Images = norm
	return &m, nil
}

// HashFileSHA256 returns the lowercase hex SHA-256 digest of a regular file.
func HashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CloseProcessGracefully gives the full grace period after WM_CLOSE or SIGTERM.
func CloseProcessGracefully(ctx context.Context, pid uint32, createTime100ns int64, grace time.Duration, posted func() error) (bool, error) {
	if alive, err := journal.ProcessAliveCheck(pid, createTime100ns); err != nil {
		return false, err
	} else if !alive {
		return true, nil
	}
	if sent, err := sendGracefulClose(pid, createTime100ns); err != nil || !sent {
		return false, err
	}
	if posted != nil {
		if err := posted(); err != nil {
			return false, err
		}
	}
	return waitProcessExit(ctx, pid, createTime100ns, grace)
}

func waitProcessExit(ctx context.Context, pid uint32, createTime100ns int64, grace time.Duration) (bool, error) {
	if grace <= 0 {
		grace = defaultGracefulCloseTimeout
	}
	deadline := time.Now().Add(grace)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if alive, err := journal.ProcessAliveCheck(pid, createTime100ns); err != nil {
			return false, err
		} else if !alive {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func validateAuthorizedImagePath(imagePath, expectedSHA256 string) (string, error) {
	return validateExecutable(imagePath, expectedSHA256, false)
}

func validateExecutable(imagePath, expectedSHA256 string, wails bool) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(imagePath))
	if cleaned == "" || !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("authorized image path must be absolute: %q", imagePath)
	}
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(cleaned), ".exe") {
		return "", fmt.Errorf("authorized Windows image must have .exe extension: %s", cleaned)
	}
	lst, err := os.Lstat(cleaned)
	if err != nil || lst.IsDir() || !lst.Mode().IsRegular() || lst.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("authorized image must be a regular non-symlink file: %s", cleaned)
	}
	for p := cleaned; ; p = filepath.Dir(p) {
		if err := checkNoReparsePoint(p); err != nil {
			return "", err
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve authorized image %s: %w", cleaned, err)
	}
	if journal.NormalizePath(resolved) != journal.NormalizePath(cleaned) {
		return "", fmt.Errorf("authorized image path contains symlink/reparse indirection: %s -> %s", cleaned, resolved)
	}
	if IsDenylistedImage(resolved) && !(wails && imageBaseName(resolved) == "reims-go.exe") {
		return "", fmt.Errorf("refused to launch denylisted image: %s", resolved)
	}
	if !IsValidSHA256Hex(strings.TrimSpace(expectedSHA256)) {
		return "", fmt.Errorf("%w: missing or invalid expected SHA-256 digest for %s", ErrUnauthorizedRelaunch, resolved)
	}
	actual, err := HashFileSHA256(resolved)
	if err != nil {
		return "", fmt.Errorf("hash authorized image %s: %w", resolved, err)
	}
	if !strings.EqualFold(actual, strings.TrimSpace(expectedSHA256)) {
		return "", fmt.Errorf("%w: digest mismatch for %s", ErrUnauthorizedRelaunch, resolved)
	}
	return resolved, nil
}

// TierBOps abstracts OS inspection, validation, close, liveness, deduplication,
// and authorized image launch so TierBExecutor is deterministic in unit tests
// while running real Win32 checks + WM_CLOSE + CreateProcess in production.
type TierBOps struct {
	InspectProcess func(pid uint32) (LiveProcessInfo, error)
	ValidateImage  func(imagePath, expectedSHA256 string) (string, error)
	// CloseGraceful calls posted after dispatch and before waiting for exit.
	CloseGraceful func(ctx context.Context, pid uint32, createTime100ns int64, grace time.Duration, posted func() error) (closed bool, err error)
	IsAlive       func(pid uint32, createTime100ns int64) (bool, error)
	FindSince     func(imagePath string, minCreateTime100ns int64, tsSessionID uint32, userSID string) ([]journal.ProcessIdentity, error)
	LaunchImage   func(imagePath, expectedSHA256 string) (pid uint32, err error)
	Now100ns      func() int64
}

// DefaultTierBOps wires the real host OS implementations.
func DefaultTierBOps() TierBOps {
	return TierBOps{
		InspectProcess: InspectLiveProcess,
		ValidateImage:  validateAuthorizedImagePath,
		CloseGraceful:  CloseProcessGracefully,
		IsAlive:        journal.ProcessAliveCheck,
		FindSince:      journal.FindProcessesSince,
		LaunchImage:    LaunchAuthorizedImage,
		Now100ns:       journal.NowFileTime100ns,
	}
}

// TierBExecutor performs crash-idempotent 5-state WAL graceful close and
// deduplicated relaunch for Tier B host reclamation.
type TierBExecutor struct {
	Ops              TierBOps
	GraceTimeout     time.Duration
	AuthorizedImages map[string]string // independent trusted allowlist: normalized path -> sha256
}

func (e *TierBExecutor) ops() TierBOps {
	def := DefaultTierBOps()
	ops := e.Ops
	if ops.InspectProcess == nil {
		ops.InspectProcess = def.InspectProcess
	}
	if ops.ValidateImage == nil {
		ops.ValidateImage = def.ValidateImage
	}
	if ops.CloseGraceful == nil {
		ops.CloseGraceful = def.CloseGraceful
	}
	if ops.IsAlive == nil {
		ops.IsAlive = def.IsAlive
	}
	if ops.FindSince == nil {
		ops.FindSince = def.FindSince
	}
	if ops.LaunchImage == nil {
		ops.LaunchImage = def.LaunchImage
	}
	if ops.Now100ns == nil {
		ops.Now100ns = def.Now100ns
	}
	return ops
}

func (e *TierBExecutor) grace() time.Duration {
	if e.GraceTimeout > 0 {
		return e.GraceTimeout
	}
	return defaultGracefulCloseTimeout
}

func (e *TierBExecutor) lookupAuthorizedDigest(imagePath string) (string, bool) {
	if len(e.AuthorizedImages) == 0 {
		return "", false
	}
	norm := journal.NormalizePath(imagePath)
	digest, ok := e.AuthorizedImages[norm]
	if !ok || !IsValidSHA256Hex(strings.TrimSpace(digest)) {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(digest)), true
}

// CloseApps verifies each candidate directly against live OS process metadata
// (SID, TS session, create time, non-elevated, non-denylisted, pre-authorized),
// then gracefully closes via WM_CLOSE while persisting every 5-state WAL step.
func (e *TierBExecutor) CloseApps(
	ctx context.Context,
	store *journal.Store,
	j *journal.SessionJournal,
	targets []TargetApp,
	protectedPIDs map[uint32]bool,
) ([]SkippedTarget, error) {
	ops := e.ops()
	grace := e.grace()
	var skipped []SkippedTarget

	j.Reclaim.Tier = "tier_b_wm_close"
	var entries []journal.AppReclaimEntry
	for _, t := range targets {
		if t.PID == 0 || protectedPIDs[t.PID] {
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: t.ImagePath, Reason: "protected_pid"})
			continue
		}
		live, err := ops.InspectProcess(t.PID)
		if err != nil {
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: t.ImagePath, Reason: "inspect_failed"})
			continue
		}
		normPath := journal.NormalizePath(live.ImagePath)
		switch {
		case live.CreateTime100ns == 0 || (t.CreateTime100ns > 0 && live.CreateTime100ns != t.CreateTime100ns):
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "create_time_mismatch"})
		case IsDenylistedImage(normPath):
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "denylisted"})
		case live.Elevated:
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "elevated"})
		case j.UserSID != "" && live.UserSID != j.UserSID:
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "cross_user_sid"})
		case j.TSSessionID > 0 && live.TSSessionID != j.TSSessionID:
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "cross_ts_session"})
		default:
			digest, ok := e.lookupAuthorizedDigest(normPath)
			if !ok {
				skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "not_in_authorized_manifest"})
				continue
			}
			// Verify real file digest and absence of symlink/reparse indirection BEFORE closing.
			if _, err := ops.ValidateImage(live.ImagePath, digest); err != nil {
				skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: normPath, Reason: "image_verification_failed"})
				continue
			}
			entries = append(entries, journal.AppReclaimEntry{
				PID:             live.PID,
				CreateTime100ns: live.CreateTime100ns,
				ImagePath:       normPath,
				ImageSHA256:     digest,
				Restartable:     true,
				Phase:           journal.WALIntentPending,
			})
		}
	}
	j.Reclaim.Apps = entries
	if store != nil {
		if err := store.Save(j); err != nil {
			return skipped, fmt.Errorf("persist reclaim intent WAL: %w", err)
		}
	}

	for i := range j.Reclaim.Apps {
		if err := ctx.Err(); err != nil {
			return skipped, err
		}
		app := &j.Reclaim.Apps[i]
		alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
		if err != nil {
			return skipped, fmt.Errorf("verify before close pid %d: %w", app.PID, err)
		}
		if !alive {
			// Exited independently while the intent was being persisted.
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				return skipped, err
			}
			if store != nil {
				if err := store.Save(j); err != nil {
					return skipped, err
				}
			}
			continue
		}
		if err := j.TransitionAppPhase(i, journal.WALMutating); err != nil {
			return skipped, err
		}
		if store != nil {
			if err := store.Save(j); err != nil {
				return skipped, err
			}
		}
		closed, err := ops.CloseGraceful(ctx, app.PID, app.CreateTime100ns, grace, func() error {
			app.CloseRequestedAtUnixNano = time.Now().UnixNano()
			if store != nil {
				return store.Save(j)
			}
			return nil
		})
		nextPhase := journal.WALCommitted
		if err != nil {
			// WM_CLOSE may already be queued. Preserve mutating for a later
			// positive identity check rather than assuming a dialog or exit.
			return skipped, fmt.Errorf("close pid %d: %w", app.PID, err)
		} else if !closed {
			app.Error = "graceful close timed out (possible unsaved dialog)"
			nextPhase = journal.WALSkippedUnsaved
		}
		if err := j.TransitionAppPhase(i, nextPhase); err != nil {
			return skipped, err
		}
		if store != nil {
			if err := store.Save(j); err != nil {
				return skipped, err
			}
		}
	}
	return skipped, nil
}

// RecoverApps idempotently restores every Tier B app entry from any crash
// point in the 5-state WAL lifecycle. Every transition and Save is checked;
// launch never runs until WALRestorePending is persisted, deduplication scan
// errors fail closed, and only images verified in AuthorizedImages are launched.
func (e *TierBExecutor) RecoverApps(
	store *journal.Store,
	j *journal.SessionJournal,
	owner string,
) error {
	if j == nil {
		return errors.New("session journal is nil")
	}
	if len(j.Reclaim.Apps) == 0 {
		return nil
	}
	ops := e.ops()
	j.BeginRecovery(owner, ops.Now100ns())
	if store != nil {
		if err := store.Save(j); err != nil {
			return fmt.Errorf("persist recovery header: %w", err)
		}
	}

	save := func() error {
		if store == nil {
			return nil
		}
		return store.Save(j)
	}

	ts := j.TSSessionID
	if j.CrossedBoot() {
		ts = journal.CurrentTSSessionID()
	}
	claimed := make(map[uint32]bool)
	for _, app := range j.Reclaim.Apps {
		if app.Phase == journal.WALRestored && app.RestoredPID != 0 {
			claimed[app.RestoredPID] = true
		}
	}
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for i := range j.Reclaim.Apps {
		app := &j.Reclaim.Apps[i]
		switch app.Phase {
		case journal.WALRestored, journal.WALSkippedUnsaved, journal.WALFailed:
			continue
		case journal.WALIntentPending:
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				recordErr(err)
				continue
			}
			if err := save(); err != nil {
				return fmt.Errorf("persist intent_pending->restored for %s: %w", app.ImagePath, err)
			}
			continue
		case journal.WALMutating:
			alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
			if err != nil {
				recordErr(fmt.Errorf("verify pid %d: %w", app.PID, err))
				continue
			}
			if alive {
				// A crash between posting WM_CLOSE and saving the timestamp
				// leaves delivery unknown. Grant one full grace period on retry.
				if app.CloseRequestedAtUnixNano == 0 {
					app.CloseRequestedAtUnixNano = time.Now().UnixNano()
					if err := save(); err != nil {
						return fmt.Errorf("persist close grace for %s: %w", app.ImagePath, err)
					}
				}
				if time.Since(time.Unix(0, app.CloseRequestedAtUnixNano)) < e.grace() {
					recordErr(fmt.Errorf("%w: pid %d", ErrClosePending, app.PID))
					continue
				}
				if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
					recordErr(err)
					continue
				}
				if err := save(); err != nil {
					return fmt.Errorf("persist mutating->restored for %s: %w", app.ImagePath, err)
				}
				continue
			}
			if err := j.TransitionAppPhase(i, journal.WALCommitted); err != nil {
				recordErr(err)
				continue
			}
			if err := j.TransitionAppPhase(i, journal.WALRestorePending); err != nil {
				recordErr(err)
				continue
			}
			if err := save(); err != nil {
				return fmt.Errorf("persist mutating->restore_pending for %s: %w", app.ImagePath, err)
			}
		case journal.WALCommitted:
			if err := j.TransitionAppPhase(i, journal.WALRestorePending); err != nil {
				recordErr(err)
				continue
			}
			if err := save(); err != nil {
				return fmt.Errorf("persist committed->restore_pending for %s: %w", app.ImagePath, err)
			}
		case journal.WALRestorePending:
			// Already persisted as restore_pending.
		default:
			recordErr(fmt.Errorf("%w: unknown app WAL phase %q for %s", journal.ErrInvalidWALTransition, app.Phase, app.ImagePath))
			continue
		}

		// Fail closed on dedup scan error: never relaunch if we cannot check
		// whether another recovery owner already relaunched this image.
		matches, err := ops.FindSince(app.ImagePath, j.RecoveryStartedAt, ts, j.UserSID)
		if err != nil {
			app.Error = fmt.Sprintf("dedup scan failed: %v", err)
			recordErr(fmt.Errorf("dedup scan for %s: %w", app.ImagePath, err))
			if sErr := save(); sErr != nil {
				return fmt.Errorf("persist dedup scan error for %s: %w", app.ImagePath, sErr)
			}
			continue
		}
		app.RestoredPID = 0
		for _, match := range matches {
			if match.PID != 0 && !claimed[match.PID] {
				app.RestoredPID = match.PID
				break
			}
		}
		if app.RestoredPID != 0 {
			claimed[app.RestoredPID] = true
			app.Error = ""
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				recordErr(err)
				continue
			}
			if err := save(); err != nil {
				return fmt.Errorf("persist dedup restored for %s: %w", app.ImagePath, err)
			}
			continue
		}

		if IsDenylistedImage(app.ImagePath) {
			app.Error = "refused to relaunch denylisted image"
			if err := j.TransitionAppPhase(i, journal.WALFailed); err != nil {
				recordErr(err)
			}
			recordErr(fmt.Errorf("refused to relaunch denylisted image %s", app.ImagePath))
			if err := save(); err != nil {
				return err
			}
			continue
		}

		expectedDigest, authorized := e.lookupAuthorizedDigest(app.ImagePath)
		if !authorized {
			app.Error = ErrUnauthorizedRelaunch.Error()
			recordErr(fmt.Errorf("%w: %s", ErrUnauthorizedRelaunch, app.ImagePath))
			// Leave in WALRestorePending so recovery stays incomplete until
			// the trusted manifest is supplied (or user explicitly resolves).
			if err := save(); err != nil {
				return err
			}
			continue
		}

		pid, err := ops.LaunchImage(app.ImagePath, expectedDigest)
		if err != nil {
			app.Error = err.Error()
			if tErr := j.TransitionAppPhase(i, journal.WALFailed); tErr != nil {
				recordErr(tErr)
			}
			recordErr(err)
		} else if pid == 0 || claimed[pid] {
			recordErr(fmt.Errorf("unverified or already restored pid %d for %s", pid, app.ImagePath))
		} else {
			claimed[pid] = true
			app.Error = ""
			app.RestoredPID = pid
			if tErr := j.TransitionAppPhase(i, journal.WALRestored); tErr != nil {
				recordErr(tErr)
			}
		}
		if err := save(); err != nil {
			return fmt.Errorf("persist relaunch outcome for %s: %w", app.ImagePath, err)
		}
	}
	return firstErr
}
