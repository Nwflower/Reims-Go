// Package journal implements the crash-idempotent schema v2 Session Journal,
// kernel-released dual locks (session_lock / recovery_lock), and single-use
// 256-bit IPC handshake tickets specified in docs/specs/native-mode-windows-v1.md.
package journal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// SchemaVersion is the frozen v1.5 Session Journal schema version.
	SchemaVersion = 2

	journalFileName      = "session-journal.json"
	sessionLockFileName  = "session.lock"
	recoveryLockFileName = "recovery.lock"

	defaultTicketTTL = 30 * time.Second
)

var (
	// ErrSessionActive indicates another native-mode Agent holds session_lock.
	ErrSessionActive = errors.New("native mode session is already active")
	// ErrRecoveryInProgress indicates another owner holds recovery_lock.
	ErrRecoveryInProgress = errors.New("native mode recovery is currently in progress")
	// ErrIncompleteJournal indicates an unfinished journal exists and must be recovered first.
	ErrIncompleteJournal = errors.New("incomplete native mode session journal requires recovery")
	// ErrInvalidWALTransition indicates an illegal per-item WAL phase change.
	ErrInvalidWALTransition = errors.New("invalid WAL phase transition")
	// ErrAgentStillAlive indicates the recorded native-mode Agent process is still running.
	ErrAgentStillAlive = errors.New("recorded native mode agent process is still alive")
	// ErrVMMStillAlive indicates the recorded VMM process is still running.
	ErrVMMStillAlive = errors.New("recorded VMM process is still alive")
	// ErrJournalOwnerMismatch indicates the journal belongs to a different user or session.
	ErrJournalOwnerMismatch = errors.New("native mode journal belongs to a different user or session")
	// ErrTicketCapacityExceeded indicates too many active unexpired IPC tickets exist.
	ErrTicketCapacityExceeded = errors.New("IPC ticket store capacity exceeded")
)

const maxActiveTickets = 64

// SessionState names the top-level native mode supervisor phase recorded in the journal.
type SessionState string

const (
	StatePreflight      SessionState = "preflight"
	StateBrokerArmed    SessionState = "broker_armed"
	StateJournalLocked  SessionState = "journal_locked"
	StateOverlayUp      SessionState = "overlay_up"
	StateWailsDetached  SessionState = "wails_detached"
	StateReclaimHost    SessionState = "reclaim_host"
	StateLaunchRuntime  SessionState = "launch_runtime"
	StateWaitFirstFrame SessionState = "wait_first_frame"
	StatePreFrameEscape SessionState = "pre_frame_escape"
	StateActiveGuest    SessionState = "active_guest"
	StateExitPrompt     SessionState = "exit_prompt"
	StateShuttingDown   SessionState = "shutting_down"
	StateForceStopping  SessionState = "force_stopping"
	StateSuspending     SessionState = "suspending"
	StateWaitVMMExit    SessionState = "wait_vmm_exit"
	StateFaultRecovery  SessionState = "fault_recovery"
	StateRestoreHost    SessionState = "restore_host"
	StateRelaunchWails  SessionState = "relaunch_wails"
	StateCompleted      SessionState = "completed"
	StateFailed         SessionState = "failed"
)

// WALPhase is the unified 5-state + terminal WAL lifecycle for every mutable
// host item (reclaimed apps, directory index attributes, one-shot login token).
type WALPhase string

const (
	WALIntentPending  WALPhase = "intent_pending"
	WALMutating       WALPhase = "mutating"
	WALCommitted      WALPhase = "committed"
	WALRestorePending WALPhase = "restore_pending"
	WALRestored       WALPhase = "restored"
	WALSkippedUnsaved WALPhase = "skipped_unsaved"
	WALFailed         WALPhase = "failed"
)

// CanTransitionWAL reports whether transitioning a WAL item from -> to obeys
// the monotonic crash-recovery lifecycle defined in native-mode-windows-v1.md §6.
func CanTransitionWAL(from, to WALPhase) bool {
	if from == to {
		return true
	}
	switch from {
	case "", WALIntentPending:
		return to == WALIntentPending || to == WALMutating || to == WALRestored || to == WALSkippedUnsaved || to == WALFailed
	case WALMutating:
		return to == WALCommitted || to == WALRestorePending || to == WALRestored || to == WALSkippedUnsaved || to == WALFailed
	case WALCommitted:
		return to == WALRestorePending || to == WALRestored
	case WALRestorePending:
		return to == WALRestored || to == WALFailed
	case WALRestored, WALSkippedUnsaved, WALFailed:
		return false
	default:
		return false
	}
}

// ProcessIdentity pins an OS process by both PID and kernel creation time to
// prevent PID-reuse misidentification during crash recovery.
type ProcessIdentity struct {
	PID             uint32 `json:"pid"`
	CreateTime100ns int64  `json:"create_time_100ns"`
}

// VMRecord records the supervised VM identity and active session generation.
type VMRecord struct {
	DriverID        string `json:"driver_id"`
	Name            string `json:"name"`
	SessionGen      uint64 `json:"session_gen"`
	VMMPID          uint32 `json:"vmm_pid"`
	CreateTime100ns int64  `json:"create_time_100ns"`
}

// AppReclaimEntry tracks one user-authorized desktop application across close
// and idempotent relaunch.
type AppReclaimEntry struct {
	PID                      uint32   `json:"pid"`
	CreateTime100ns          int64    `json:"create_time_100ns"`
	ImagePath                string   `json:"image_path"`
	ImageSHA256              string   `json:"image_sha256,omitempty"`
	Restartable              bool     `json:"restartable"`
	Phase                    WALPhase `json:"phase"`
	CloseRequestedAtUnixNano int64    `json:"close_requested_at_unix_nano,omitempty"`
	RestoredPID              uint32   `json:"restored_pid,omitempty"`
	Error                    string   `json:"error,omitempty"`
}

// ReclaimSection records the active reclaim tier and per-application WAL items.
type ReclaimSection struct {
	Tier string            `json:"tier"` // "tier_a_rm" | "tier_b_wm_close" | "linux_cgroup" | "none"
	Apps []AppReclaimEntry `json:"apps,omitempty"`
}

// IndexAttrEntry records a VM directory's original content-indexing attribute.
type IndexAttrEntry struct {
	Path          string   `json:"path"`
	HadNotIndexed bool     `json:"had_not_indexed"`
	Phase         WALPhase `json:"phase"`
}

// HostMutations records reversible host-side changes made during native mode.
type HostMutations struct {
	ShellWasExplorer bool             `json:"shell_was_explorer"`
	IndexAttrs       []IndexAttrEntry `json:"index_attrs,omitempty"`
	OneShotTokenID   string           `json:"one_shot_token_id"`
	OneShotEntryName string           `json:"one_shot_entry_name,omitempty"`
	OneShotPhase     WALPhase         `json:"one_shot_phase"`
}

// FrozenScope records the original state before a cgroup.freeze write.
type FrozenScope struct {
	Path      string `json:"path"`
	Dev       uint64 `json:"dev"`
	Inode     uint64 `json:"inode"`
	WasFrozen bool   `json:"was_frozen"`
}

// LinuxRecovery is written ahead of VT and freezer operations. Entries are
// removed only after rollback, so a new watchdog can resume in reverse order.
type LinuxRecovery struct {
	OriginalVT int           `json:"original_vt,omitempty"`
	TargetVT   int           `json:"target_vt,omitempty"`
	Protected  []string      `json:"protected,omitempty"`
	Scopes     []FrozenScope `json:"scopes,omitempty"`
}

// SessionJournal is the persisted crash-recovery WAL for one native mode session.
type SessionJournal struct {
	Schema            int             `json:"schema"`
	SessionID         string          `json:"session_id"`
	TSSessionID       uint32          `json:"ts_session_id"`
	UserSID           string          `json:"user_sid"`
	LogonLUID         string          `json:"logon_luid"`
	BootGeneration    int64           `json:"boot_generation"`
	State             SessionState    `json:"state"`
	BrokerLost        bool            `json:"broker_lost,omitempty"`
	RecoveryOwner     string          `json:"recovery_owner"`
	RecoveryStartedAt int64           `json:"recovery_started_at"`
	Agent             ProcessIdentity `json:"agent"`
	Watchdog          ProcessIdentity `json:"watchdog"`
	RMBroker          ProcessIdentity `json:"rm_broker"`
	RMBrokerEndpoint  string          `json:"rm_broker_endpoint,omitempty"`
	VM                VMRecord        `json:"vm"`
	Reclaim           ReclaimSection  `json:"reclaim"`
	Linux             *LinuxRecovery  `json:"linux,omitempty"`
	HostMutations     HostMutations   `json:"host_mutations"`
}

// NewSessionJournal constructs a schema v2 journal populated with current OS
// session identity fields. Long-lived Agent supervisors MUST call
// SetCurrentAgentIdentity before persisting StateJournalLocked.
func NewSessionJournal(sessionID string) SessionJournal {
	if strings.TrimSpace(sessionID) == "" {
		sessionID = GenerateSessionID()
	}
	return SessionJournal{
		Schema:         SchemaVersion,
		SessionID:      sessionID,
		TSSessionID:    CurrentTSSessionID(),
		UserSID:        CurrentUserSID(),
		LogonLUID:      CurrentLogonLUID(),
		BootGeneration: BootGeneration(),
		State:          StateJournalLocked,
		Reclaim:        ReclaimSection{Tier: "none"},
		HostMutations: HostMutations{
			OneShotPhase: WALRestored,
		},
	}
}

// SetCurrentAgentIdentity stamps the current OS process PID and kernel creation
// timestamp into j.Agent so Watchdog and independent recovery can reliably
// verify liveness or terminate a hung Agent without PID reuse.
func (j *SessionJournal) SetCurrentAgentIdentity() error {
	if j == nil {
		return errors.New("session journal is nil")
	}
	pid := uint32(os.Getpid())
	ct, ok := ProcessCreateTime100ns(pid)
	if !ok || ct <= 0 {
		return fmt.Errorf("failed to query current agent process create time for pid=%d", pid)
	}
	j.Agent = ProcessIdentity{
		PID:             pid,
		CreateTime100ns: ct,
	}
	return nil
}

// GenerateSessionID returns a unique native-mode session identifier.
func GenerateSessionID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("nm-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// BeginRecovery assigns recovery ownership while preserving RecoveryStartedAt
// as immutable once first persisted (preventing duplicate relaunches across
// Agent -> Watchdog -> startup recovery handovers).
func (j *SessionJournal) BeginRecovery(owner string, nowFileTime100ns int64) {
	if j == nil {
		return
	}
	j.RecoveryOwner = owner
	if j.RecoveryStartedAt == 0 {
		if nowFileTime100ns <= 0 {
			nowFileTime100ns = NowFileTime100ns()
		}
		j.RecoveryStartedAt = nowFileTime100ns
	}
}

// TransitionAppPhase validates and updates apps[idx].Phase.
func (j *SessionJournal) TransitionAppPhase(idx int, next WALPhase) error {
	if j == nil || idx < 0 || idx >= len(j.Reclaim.Apps) {
		return fmt.Errorf("%w: app index %d out of range", ErrInvalidWALTransition, idx)
	}
	cur := j.Reclaim.Apps[idx].Phase
	if !CanTransitionWAL(cur, next) {
		return fmt.Errorf("%w: app %q %s -> %s", ErrInvalidWALTransition, j.Reclaim.Apps[idx].ImagePath, cur, next)
	}
	j.Reclaim.Apps[idx].Phase = next
	return nil
}

// TransitionIndexAttrPhase validates and updates host_mutations.index_attrs[idx].Phase.
func (j *SessionJournal) TransitionIndexAttrPhase(idx int, next WALPhase) error {
	if j == nil || idx < 0 || idx >= len(j.HostMutations.IndexAttrs) {
		return fmt.Errorf("%w: index attr index %d out of range", ErrInvalidWALTransition, idx)
	}
	cur := j.HostMutations.IndexAttrs[idx].Phase
	if !CanTransitionWAL(cur, next) {
		return fmt.Errorf("%w: index attr %q %s -> %s", ErrInvalidWALTransition, j.HostMutations.IndexAttrs[idx].Path, cur, next)
	}
	j.HostMutations.IndexAttrs[idx].Phase = next
	return nil
}

// TransitionOneShotPhase validates and updates host_mutations.one_shot_phase.
func (j *SessionJournal) TransitionOneShotPhase(next WALPhase) error {
	if j == nil {
		return ErrInvalidWALTransition
	}
	cur := j.HostMutations.OneShotPhase
	if !CanTransitionWAL(cur, next) {
		return fmt.Errorf("%w: one-shot %s -> %s", ErrInvalidWALTransition, cur, next)
	}
	j.HostMutations.OneShotPhase = next
	return nil
}

// HasPendingItems reports whether any per-item WAL record (apps, directory
// index attributes, or one-shot login token) has not reached a terminal state.
func (j *SessionJournal) HasPendingItems() bool {
	if j == nil {
		return false
	}
	if j.Linux != nil && (j.Linux.OriginalVT != 0 || len(j.Linux.Scopes) != 0) {
		return true
	}
	for _, app := range j.Reclaim.Apps {
		switch app.Phase {
		case WALRestored, WALSkippedUnsaved, WALFailed:
		default:
			return true
		}
	}
	for _, attr := range j.HostMutations.IndexAttrs {
		if attr.Phase != WALRestored {
			return true
		}
	}
	if j.HostMutations.OneShotPhase != "" && j.HostMutations.OneShotPhase != WALRestored {
		return true
	}
	if strings.TrimSpace(j.HostMutations.OneShotTokenID) != "" && j.HostMutations.OneShotPhase != WALRestored {
		return true
	}
	return false
}

// NeedsRecovery reports whether j represents an unfinished session or still
// carries any unclosed per-item WAL mutations.
func (j *SessionJournal) NeedsRecovery() bool {
	if j == nil {
		return false
	}
	if j.HasPendingItems() {
		return true
	}
	return j.State != StateCompleted && j.State != StateFailed
}

// VerifyOwner verifies that j belongs to the current OS user SID and (on
// Windows) the current non-zero Terminal Services session ID. Fails closed on
// empty SID or zero TS session ID on either side.
func (j *SessionJournal) VerifyOwner() error {
	return VerifyRecoveryOwner(j, false)
}

// VerifyRecoveryOwner allows a changed terminal session only for startup
// recovery after a proven reboot. Live takeover and admission use VerifyOwner.
func VerifyRecoveryOwner(j *SessionJournal, allowCrossBoot bool) error {
	if j == nil {
		return errors.New("session journal is nil")
	}
	curSID := CurrentUserSID()
	if strings.TrimSpace(j.UserSID) == "" || strings.TrimSpace(curSID) == "" || j.UserSID != curSID {
		return fmt.Errorf("%w: journal SID %q != current %q", ErrJournalOwnerMismatch, j.UserSID, curSID)
	}
	if runtime.GOOS == "windows" {
		curTS := CurrentTSSessionID()
		if !j.matchesTerminalSession(curTS, BootGeneration(), allowCrossBoot) {
			return fmt.Errorf("%w: journal TS session %d != current %d", ErrJournalOwnerMismatch, j.TSSessionID, curTS)
		}
	}
	return nil
}

// CrossedBoot requires two known boot generations. A missing value proves nothing.
func (j *SessionJournal) CrossedBoot() bool {
	return j.crossedBoot(BootGeneration())
}

func (j *SessionJournal) crossedBoot(current int64) bool {
	return j.BootGeneration > 0 && current > 0 && j.BootGeneration != current
}

func (j *SessionJournal) matchesTerminalSession(ts uint32, boot int64, allowCrossBoot bool) bool {
	return j.TSSessionID != 0 && ts != 0 && (j.TSSessionID == ts || (allowCrossBoot && j.crossedBoot(boot)))
}

// VerifyRecoveryPreconditions enforces native-mode-windows-v1.md §4.4 before
// an independent recovery owner mutates host state: fail-closed user/session
// ownership verification, Agent confirmed dead, and VMM confirmed dead.
func (j *SessionJournal) VerifyRecoveryPreconditions() error {
	if j == nil {
		return nil
	}
	if err := VerifyRecoveryOwner(j, true); err != nil {
		return err
	}
	if j.Agent.PID > 0 {
		if j.Agent.CreateTime100ns <= 0 {
			return fmt.Errorf("%w: pid=%d lacks create_time_100ns", ErrAgentStillAlive, j.Agent.PID)
		}
		alive, err := ProcessAliveCheck(j.Agent.PID, j.Agent.CreateTime100ns)
		if err != nil {
			return fmt.Errorf("%w: cannot verify exit of pid=%d: %v", ErrAgentStillAlive, j.Agent.PID, err)
		}
		if alive {
			return fmt.Errorf("%w: pid=%d", ErrAgentStillAlive, j.Agent.PID)
		}
	}
	if j.VM.VMMPID > 0 {
		if j.VM.CreateTime100ns <= 0 {
			return fmt.Errorf("%w: pid=%d lacks create_time_100ns", ErrVMMStillAlive, j.VM.VMMPID)
		}
		alive, err := ProcessAliveCheck(j.VM.VMMPID, j.VM.CreateTime100ns)
		if err != nil {
			return fmt.Errorf("%w: cannot verify exit of pid=%d: %v", ErrVMMStillAlive, j.VM.VMMPID, err)
		}
		if alive {
			return fmt.Errorf("%w: pid=%d", ErrVMMStillAlive, j.VM.VMMPID)
		}
	}
	return nil
}

// LockHandle represents an acquired kernel-backed OS file lock.
type LockHandle struct {
	file *os.File
	once sync.Once
}

// Release unlocks and closes the underlying OS file handle.
func (l *LockHandle) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.file != nil {
			filelock.Unlock(l.file)
			_ = l.file.Close()
			l.file = nil
		}
	})
}

// Store manages the native-mode journal directory, dual OS file locks, and
// atomic WAL persistence under <dataRoot>/native-mode.
type Store struct {
	dir      string
	dirReady atomic.Bool
}

// NewStore creates a Store rooted at <dataRoot>/native-mode.
func NewStore(dataRoot string) *Store {
	return &Store{dir: filepath.Join(strings.TrimSpace(dataRoot), "native-mode")}
}

// Dir returns the directory holding the journal and lock files.
func (s *Store) Dir() string { return s.dir }

// JournalPath returns the absolute path of session-journal.json.
func (s *Store) JournalPath() string { return filepath.Join(s.dir, journalFileName) }

func (s *Store) ensureDir() error {
	if s.dirReady.Load() {
		return nil
	}
	if strings.TrimSpace(s.dir) == "" {
		return errors.New("native-mode journal directory is empty")
	}
	// Cache only success so a transient creation failure remains retryable.
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	s.dirReady.Store(true)
	return nil
}

// withDir retries once if an external cleanup removed the cached directory.
func (s *Store) withDir(op func() error) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	err := op()
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.dirReady.Store(false)
	if err := s.ensureDir(); err != nil {
		return err
	}
	return op()
}

func (s *Store) tryAcquireLock(name string, busyErr error) (*LockHandle, error) {
	path := filepath.Join(s.dir, name)
	var f *os.File
	err := s.withDir(func() error {
		var err error
		f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	ok, err := filelock.TryLock(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", name, err)
	}
	if !ok {
		_ = f.Close()
		return nil, busyErr
	}
	return &LockHandle{file: f}, nil
}

// TryAcquireSessionLock takes an immediate exclusive kernel lock on session.lock.
func (s *Store) TryAcquireSessionLock() (*LockHandle, error) {
	return s.tryAcquireLock(sessionLockFileName, ErrSessionActive)
}

// TryAcquireRecoveryLock takes an immediate exclusive kernel lock on recovery.lock.
func (s *Store) TryAcquireRecoveryLock() (*LockHandle, error) {
	return s.tryAcquireLock(recoveryLockFileName, ErrRecoveryInProgress)
}

// CheckPreflightClean enforces the v1.5 admission invariants: neither
// recovery.lock nor session.lock may be held, and no incomplete journal may
// remain on disk.
func (s *Store) CheckPreflightClean() error {
	recLock, err := s.TryAcquireRecoveryLock()
	if err != nil {
		return err
	}
	defer recLock.Release()

	sessLock, err := s.TryAcquireSessionLock()
	if err != nil {
		return err
	}
	defer sessLock.Release()

	j, exists, err := s.Load()
	if err != nil {
		return fmt.Errorf("read existing native-mode journal: %w", err)
	}
	if exists && j.NeedsRecovery() {
		return fmt.Errorf("%w: session %s in state %s", ErrIncompleteJournal, j.SessionID, j.State)
	}
	return nil
}

// Save atomically persists j to session-journal.json.
func (s *Store) Save(j *SessionJournal) error {
	if j == nil {
		return errors.New("session journal is nil")
	}
	if j.Schema == 0 {
		j.Schema = SchemaVersion
	}
	return s.withDir(func() error {
		return atomicfile.WriteJSON(s.JournalPath(), j, 0o600)
	})
}

// Load reads session-journal.json from disk. When the file does not exist,
// Load returns (nil, false, nil).
func (s *Store) Load() (*SessionJournal, bool, error) {
	raw, err := os.ReadFile(s.JournalPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var j SessionJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", journalFileName, err)
	}
	if j.Schema != SchemaVersion {
		return nil, true, fmt.Errorf("unsupported session journal schema %d (want %d)", j.Schema, SchemaVersion)
	}
	return &j, true, nil
}

// Remove deletes session-journal.json after recovery completes.
func (s *Store) Remove() error {
	if err := os.Remove(s.JournalPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// TicketStore issues and atomically consumes single-use 256-bit IPC handshake
// tickets bounded by a short TTL (default 30s).
type TicketStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	tickets map[string]time.Time
}

// NewTicketStore creates a single-use handshake ticket store.
func NewTicketStore(ttl time.Duration) *TicketStore {
	if ttl <= 0 {
		ttl = defaultTicketTTL
	}
	return &TicketStore{
		ttl:     ttl,
		now:     time.Now,
		tickets: make(map[string]time.Time),
	}
}

// Issue mints a 256-bit cryptographically random hex ticket, enforcing a hard
// cap on active unexpired tickets.
func (t *TicketStore) Issue() (string, error) {
	now := t.now()
	t.mu.Lock()
	t.pruneLocked(now)
	if len(t.tickets) >= maxActiveTickets {
		t.mu.Unlock()
		return "", ErrTicketCapacityExceeded
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.mu.Unlock()
		return "", fmt.Errorf("generate IPC ticket: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	t.tickets[token] = now.Add(t.ttl)
	t.mu.Unlock()
	return token, nil
}

// Consume atomically validates and deletes token, returning true at most once
// before its TTL expires.
func (t *TicketStore) Consume(token string) bool {
	if len(token) != 64 {
		return false
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(now)
	exp, ok := t.tickets[token]
	if !ok {
		return false
	}
	delete(t.tickets, token)
	return !now.After(exp)
}

func (t *TicketStore) pruneLocked(now time.Time) {
	for tok, exp := range t.tickets {
		if now.After(exp) {
			delete(t.tickets, tok)
		}
	}
}
