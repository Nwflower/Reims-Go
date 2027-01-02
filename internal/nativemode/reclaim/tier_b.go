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
	"slices"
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
	return (*imageCache)(nil).hash(path)
}

type imageKey struct{ volume, index uint64 }
type pinnedImage struct {
	file   *os.File
	digest string
}
type imageCache struct {
	pinned map[imageKey]pinnedImage
	onHash func()
}

func (c *imageCache) Close() {
	for _, entry := range c.pinned {
		entry.file.Close()
	}
	c.pinned = nil
}

func (c *imageCache) hash(path string) (string, error) {
	// Each lookup opens the path again, even if its parent has been redirected.
	if c != nil {
		if f, key := pinImage(path); f != nil {
			if entry, ok := c.pinned[key]; ok {
				f.Close()
				return entry.digest, nil
			}
			digest, err := c.readHash(f)
			if err != nil {
				f.Close()
				return "", err
			}
			if c.pinned == nil {
				c.pinned = make(map[imageKey]pinnedImage)
			}
			c.pinned[key] = pinnedImage{f, digest}
			return digest, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return c.readHash(f)
}

func (c *imageCache) readHash(f *os.File) (string, error) {
	if c != nil && c.onHash != nil {
		c.onHash()
	}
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
	return (*imageCache)(nil).validate(imagePath, expectedSHA256, wails)
}

func (c *imageCache) validate(imagePath, expectedSHA256 string, wails bool) (string, error) {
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
	if IsDenylistedImage(resolved) && !(wails && desktopName.MatchString(imageBaseName(resolved))) {
		return "", fmt.Errorf("refused to launch denylisted image: %s", resolved)
	}
	if !IsValidSHA256Hex(strings.TrimSpace(expectedSHA256)) {
		return "", fmt.Errorf("%w: missing or invalid expected SHA-256 digest for %s", ErrUnauthorizedRelaunch, resolved)
	}
	actual, err := c.hash(resolved)
	if err != nil {
		return "", fmt.Errorf("hash authorized image %s: %w", resolved, err)
	}
	if !strings.EqualFold(actual, strings.TrimSpace(expectedSHA256)) {
		return "", fmt.Errorf("%w: digest mismatch for %s", ErrUnauthorizedRelaunch, resolved)
	}
	return resolved, nil
}

func LaunchAuthorizedImage(path, digest string) (uint32, error) {
	return (*imageCache)(nil).launch(path, digest, launchVerified)
}

func (c *imageCache) launch(path, digest string, start func(string) (uint32, error)) (uint32, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	if !filepath.IsAbs(path) {
		return 0, fmt.Errorf("authorized image path must be absolute: %q", path)
	}
	unlock, err := lockImage(path)
	if err != nil {
		return 0, err
	}
	defer unlock()
	cleaned, err := c.validate(path, digest, false)
	if err != nil {
		return 0, err
	}
	return start(cleaned)
}

type windowIndex map[uint32][]uintptr

func sendGracefulClose(pid uint32, ct int64) (bool, error) {
	index := windowIndex{pid: nil}
	if err := collectWindows(index); err != nil {
		return false, err
	}
	return postClose(pid, ct, index[pid])
}

// TierBOps abstracts OS inspection, validation, close, liveness, deduplication,
// and authorized image launch so TierBExecutor is deterministic in unit tests
// while running real Win32 checks + WM_CLOSE + CreateProcess in production.
type TierBOps struct {
	FindBatch      func([]string, int64, uint32, string) (map[string][]journal.ProcessIdentity, map[string]error, error)
	collect        func(windowIndex) error
	post           func(uint32, int64, []uintptr) (bool, error)
	save           func(*journal.SessionJournal) error
	onHash         func()
	start          func(string) (uint32, error)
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
		FindSince:      journal.FindProcessesSince,
		LaunchImage:    LaunchAuthorizedImage,
		IsAlive:        journal.ProcessAliveCheck,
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

func (e *TierBExecutor) ops(single bool) (TierBOps, *imageCache) {
	def := DefaultTierBOps()
	ops := e.Ops
	if ops.InspectProcess == nil {
		ops.InspectProcess = def.InspectProcess
	}
	if single {
		if ops.CloseGraceful == nil && ops.collect == nil && ops.post == nil {
			ops.CloseGraceful = def.CloseGraceful
		}
		if ops.FindBatch == nil && ops.FindSince == nil {
			ops.FindSince = def.FindSince
		}
		if ops.ValidateImage == nil && ops.onHash == nil {
			ops.ValidateImage = def.ValidateImage
		}
		if ops.LaunchImage == nil && ops.start == nil && ops.onHash == nil {
			ops.LaunchImage = def.LaunchImage
		}
	}
	cache := &imageCache{onHash: ops.onHash}
	if ops.ValidateImage == nil {
		ops.ValidateImage = func(path, digest string) (string, error) { return cache.validate(path, digest, false) }
	}
	if ops.collect == nil {
		ops.collect = collectWindows
	}
	if ops.post == nil {
		ops.post = postClose
	}
	if ops.IsAlive == nil {
		ops.IsAlive = def.IsAlive
	}
	if ops.FindSince == nil && ops.FindBatch == nil {
		ops.FindBatch = journal.FindProcessesSinceBatch
	}
	if ops.LaunchImage == nil {
		start := ops.start
		if start == nil {
			start = launchVerified
		}
		ops.LaunchImage = func(path, digest string) (uint32, error) { return cache.launch(path, digest, start) }
	}
	if ops.Now100ns == nil {
		ops.Now100ns = def.Now100ns
	}
	return ops, cache
}

// stage keeps the working journal independent of both the caller and each
// saved snapshot, including when a callback saves midway through dispatch.
func (ops TierBOps) stage(store *journal.Store, dst *journal.SessionJournal) (*journal.SessionJournal, func() error) {
	work := cloneJournal(dst)
	return work, func() error {
		candidate := cloneJournal(work)
		if err := ops.persist(store, candidate); err != nil {
			return err
		}
		*dst = *candidate
		return nil
	}
}

func cloneJournal(src *journal.SessionJournal) *journal.SessionJournal {
	j := *src
	j.Reclaim.Apps = slices.Clone(src.Reclaim.Apps)
	j.HostMutations.IndexAttrs = slices.Clone(src.HostMutations.IndexAttrs)
	if src.Linux != nil {
		linux := *src.Linux
		linux.Protected = slices.Clone(linux.Protected)
		linux.Scopes = slices.Clone(linux.Scopes)
		j.Linux = &linux
	}
	return &j
}

func (ops TierBOps) persist(store *journal.Store, j *journal.SessionJournal) error {
	if ops.save != nil {
		return ops.save(j)
	}
	if store != nil {
		return store.Save(j)
	}
	return nil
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
	ops, cache := e.ops(len(targets) == 1)
	defer cache.Close()
	j, save := ops.stage(store, j)
	entries, skipped := e.authorizedApps(ops, j, targets, protectedPIDs)
	j.Reclaim.Tier = "tier_b_wm_close"
	j.Reclaim.Apps = entries
	return skipped, e.closeAuthorized(ctx, ops, j, save)
}

// Both tiers require the same live identity and a verified fallback image.
func (e *TierBExecutor) authorizedApps(ops TierBOps, j *journal.SessionJournal, targets []TargetApp, protectedPIDs map[uint32]bool) ([]journal.AppReclaimEntry, []SkippedTarget) {
	seen := map[uint32]bool{}
	var skipped []SkippedTarget

	var entries []journal.AppReclaimEntry
	for _, t := range targets {
		if t.PID == 0 || protectedPIDs[t.PID] {
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: t.ImagePath, Reason: "protected_pid"})
			continue
		}
		if seen[t.PID] {
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: t.ImagePath, Reason: "duplicate_pid"})
			continue
		}
		live, err := ops.InspectProcess(t.PID)
		if err != nil || live.PID != t.PID {
			skipped = append(skipped, SkippedTarget{PID: t.PID, ImagePath: t.ImagePath, Reason: "inspect_failed"})
			continue
		}
		normPath := journal.NormalizePath(live.ImagePath)
		switch {
		case live.CreateTime100ns <= 0 || (t.CreateTime100ns > 0 && live.CreateTime100ns != t.CreateTime100ns):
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
			seen[t.PID] = true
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
	return entries, skipped
}

func (e *TierBExecutor) closeAuthorized(ctx context.Context, ops TierBOps, j *journal.SessionJournal, save func() error) error {
	entries := j.Reclaim.Apps

	if err := save(); err != nil {
		return fmt.Errorf("persist reclaim intent WAL: %w", err)
	}
	index := make(windowIndex, len(entries))
	for i, app := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
		if err != nil {
			return fmt.Errorf("verify before close pid %d: %w", app.PID, err)
		}
		if alive {
			index[app.PID] = nil
		} else if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
			return err
		}
	}
	if len(entries) == 0 {
		return nil
	}
	if len(index) > 0 && ops.CloseGraceful == nil {
		if err := ops.collect(index); err != nil {
			return err
		}
	}
	for i, app := range entries {
		if _, ok := index[app.PID]; ok {
			if err := j.TransitionAppPhase(i, journal.WALMutating); err != nil {
				return err
			}
		}
	}
	if err := save(); err != nil || len(index) == 0 {
		return err
	}
	return ops.dispatch(ctx, j, index, e.grace(), save)
}

// All windows receive asynchronous posts before any exit polling. A partial
// dispatch or unknown liveness leaves the affected entry recoverable.
func (ops TierBOps) dispatch(ctx context.Context, j *journal.SessionJournal, index windowIndex, grace time.Duration, save func() error) error {
	var waiting []int
	var firstErr error
	for i := range j.Reclaim.Apps {
		app := &j.Reclaim.Apps[i]
		hwnds, ok := index[app.PID]
		if !ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			firstErr = err
			// No post was attempted for this entry.
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				return err
			}
			continue
		}
		if ops.CloseGraceful != nil {
			// Compatibility for injected synchronous close implementations.
			closed, err := ops.CloseGraceful(ctx, app.PID, app.CreateTime100ns, grace, func() error {
				app.CloseRequestedAtUnixNano = time.Now().UnixNano()
				return save()
			})
			if err != nil {
				return fmt.Errorf("close pid %d: %w", app.PID, err)
			}
			if err := finishClose(j, i, closed); err != nil {
				return err
			}
			continue
		}
		alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
		if err != nil {
			firstErr = err
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				return err
			}
			continue
		}
		if !alive {
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				return err
			}
			continue
		}
		sent, err := ops.post(app.PID, app.CreateTime100ns, hwnds)
		if err != nil {
			firstErr = errors.Join(firstErr, fmt.Errorf("close pid %d: %w", app.PID, err))
			app.Error = err.Error()
			if !sent {
				if err := j.TransitionAppPhase(i, journal.WALFailed); err != nil {
					return err
				}
			} else {
				// Some windows were already notified. Recovery must check for exit.
				app.CloseRequestedAtUnixNano = time.Now().UnixNano()
			}
			continue
		}
		if !sent {
			if err := finishClose(j, i, false); err != nil {
				return err
			}
			continue
		}
		app.CloseRequestedAtUnixNano = time.Now().UnixNano()
		waiting = append(waiting, i)
	}
	deadline := time.Now().Add(grace)
	if err := save(); err != nil {
		return err
	}
	if len(waiting) == 0 {
		return firstErr
	}
	for len(waiting) > 0 {
		remaining := waiting[:0]
		for _, i := range waiting {
			app := &j.Reclaim.Apps[i]
			alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
			if err != nil {
				return fmt.Errorf("wait pid %d: %w", app.PID, err)
			}
			if alive && time.Now().Before(deadline) {
				remaining = append(remaining, i)
				continue
			}
			if err := finishClose(j, i, !alive); err != nil {
				return err
			}
		}
		waiting = remaining
		if len(waiting) > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(50*time.Millisecond, time.Until(deadline))):
			}
		}
	}
	return errors.Join(firstErr, save())
}

func finishClose(j *journal.SessionJournal, i int, closed bool) error {
	if closed {
		return j.TransitionAppPhase(i, journal.WALCommitted)
	}
	j.Reclaim.Apps[i].Error = "graceful close timed out (possible unsaved dialog)"
	return j.TransitionAppPhase(i, journal.WALSkippedUnsaved)
}
