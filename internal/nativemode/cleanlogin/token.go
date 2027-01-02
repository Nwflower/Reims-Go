// Package cleanlogin implements the optional Windows Clean Login one-shot
// token store (atomic issue/consume/revoke) and the Win11 24H2+ 5-layer Full
// Screen Experience (FSE) probe specified in docs/specs/native-mode-windows-v1.md.
package cleanlogin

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
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	oneShotTokenSchema = 1
	defaultOneShotTTL  = 10 * time.Minute // frozen v1.5 spec default
)

var (
	// ErrTokenOwnerMismatch indicates the persisted one-shot token belongs to a
	// different user SID or Windows TS session and cannot be revoked/consumed.
	ErrTokenOwnerMismatch = errors.New("one-shot clean-login token owner mismatch")
	// ErrTokenMismatch indicates the persisted token ID does not match the journal.
	ErrTokenMismatch = errors.New("one-shot clean-login token ID mismatch")
	// ErrTokenExpired indicates the one-shot token exceeded its TTL.
	ErrTokenExpired = errors.New("one-shot clean-login token expired")
	// ErrTokenBootGenMismatch indicates the one-shot token belongs to a prior OS boot.
	ErrTokenBootGenMismatch = errors.New("one-shot clean-login token boot generation mismatch")
)

// OneShotTokenRecord stores the metadata of a pending one-shot clean-login
// enrollment bound to SID, Windows TS session, BootGeneration, and TTL.
type OneShotTokenRecord struct {
	Schema            int    `json:"schema"`
	TokenID           string `json:"token_id"`
	UserSID           string `json:"user_sid"`
	TSSessionID       uint32 `json:"ts_session_id"`
	BootGeneration    int64  `json:"boot_generation"`
	IssuedAtUnixNano  int64  `json:"issued_at_unix_nano"`
	ExpiresAtUnixNano int64  `json:"expires_at_unix_nano"`
}

// OneShotStore manages the owner-bound single-use clean-login token record
// persisted under <DataRoot>/native-mode/oneshot-token.json.
type OneShotStore struct {
	DataRoot string
	nowFn    func() time.Time
}

func (s *OneShotStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Path returns the canonical 0600 file path for the one-shot token record.
func (s *OneShotStore) Path() string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(s.DataRoot)), "native-mode", "oneshot-token.json")
}

func (s *OneShotStore) lock() (func(), error) {
	p := filepath.Join(filepath.Clean(strings.TrimSpace(s.DataRoot)), "native-mode", "oneshot-token.lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !ok {
		_ = f.Close()
		return nil, errors.New("one-shot token store is locked by another operation")
	}
	return func() {
		filelock.Unlock(f)
		_ = f.Close()
	}, nil
}

// NewTokenID generates a cryptographically random 256-bit hex token ID so
// callers can persist WALIntentPending BEFORE creating the token file (P1-5).
func NewTokenID() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate one-shot token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// Issue creates and atomically persists a SID/Session/BootGen/TTL-bound
// single-use clean-login token record (default TTL 10 minutes per v1.5 spec).
func (s *OneShotStore) Issue(ttl time.Duration) (OneShotTokenRecord, error) {
	tokID, err := NewTokenID()
	if err != nil {
		return OneShotTokenRecord{}, err
	}
	return s.IssueWithID(tokID, ttl)
}

// IssueWithID creates and atomically persists a token record with a caller-
// generated 64-hex tokenID that has already been recorded in WALIntentPending.
func (s *OneShotStore) IssueWithID(tokenID string, ttl time.Duration) (OneShotTokenRecord, error) {
	if s == nil || strings.TrimSpace(s.DataRoot) == "" {
		return OneShotTokenRecord{}, errors.New("empty data root")
	}
	tokID := strings.TrimSpace(tokenID)
	if len(tokID) != 64 {
		return OneShotTokenRecord{}, errors.New("one-shot token ID must be 64 hex characters")
	}
	if _, err := hex.DecodeString(tokID); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("invalid one-shot token ID hex: %w", err)
	}
	unlock, err := s.lock()
	if err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("lock one-shot token store: %w", err)
	}
	defer unlock()
	if ttl <= 0 {
		ttl = defaultOneShotTTL
	}
	now := s.now()
	rec := OneShotTokenRecord{
		Schema:            oneShotTokenSchema,
		TokenID:           tokID,
		UserSID:           journal.CurrentUserSID(),
		TSSessionID:       journal.CurrentTSSessionID(),
		BootGeneration:    journal.BootGeneration(),
		IssuedAtUnixNano:  now.UnixNano(),
		ExpiresAtUnixNano: now.Add(ttl).UnixNano(),
	}
	p := s.Path()
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return OneShotTokenRecord{}, err
	}
	if err := atomicfile.Write(p, data, 0o600); err != nil {
		return OneShotTokenRecord{}, err
	}
	return rec, nil
}

func validateRecordIdentity(rec OneShotTokenRecord, expectedTokenID string) error {
	if rec.Schema != oneShotTokenSchema || rec.TokenID != expectedTokenID {
		return fmt.Errorf("%w: file has %q, expected %q", ErrTokenMismatch, rec.TokenID, expectedTokenID)
	}
	curSID := journal.CurrentUserSID()
	if curSID == "" || rec.UserSID == "" || rec.UserSID != curSID {
		return fmt.Errorf("%w: file SID=%q current=%q", ErrTokenOwnerMismatch, rec.UserSID, curSID)
	}
	if runtime.GOOS == "windows" {
		curTS := journal.CurrentTSSessionID()
		if curTS == 0 || rec.TSSessionID == 0 || rec.TSSessionID != curTS {
			return fmt.Errorf("%w: file ts=%d current=%d", ErrTokenOwnerMismatch, rec.TSSessionID, curTS)
		}
	}
	return nil
}

// Consume atomically claims and deletes the persisted one-shot token under an
// exclusive OS file lock so concurrent consumers can never double-consume, then
// validates TokenID, UserSID, Windows TS Session, BootGeneration, and TTL.
func (s *OneShotStore) Consume(tokenID string) (OneShotTokenRecord, error) {
	if s == nil || strings.TrimSpace(s.DataRoot) == "" || strings.TrimSpace(tokenID) == "" {
		return OneShotTokenRecord{}, errors.New("data_root and token_id are required to consume one-shot token")
	}
	unlock, err := s.lock()
	if err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("lock one-shot token store: %w", err)
	}
	defer unlock()

	tokenID = strings.TrimSpace(tokenID)
	p := s.Path()
	raw, err := os.ReadFile(p)
	if err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("read one-shot token (%s): %w", p, err)
	}
	var rec OneShotTokenRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("parse one-shot token record: %w", err)
	}
	if err := validateRecordIdentity(rec, tokenID); err != nil {
		return OneShotTokenRecord{}, err
	}
	if err := os.Remove(p); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("consume one-shot token (%s): %w", p, err)
	}
	curBoot := journal.BootGeneration()
	if curBoot != 0 && rec.BootGeneration != curBoot {
		return OneShotTokenRecord{}, fmt.Errorf("%w: token boot_gen=%d current=%d", ErrTokenBootGenMismatch, rec.BootGeneration, curBoot)
	}
	if s.now().UnixNano() > rec.ExpiresAtUnixNano {
		return OneShotTokenRecord{}, ErrTokenExpired
	}
	return rec, nil
}

// Revoke idempotently deletes the persisted one-shot clean-login token matching
// tokenID and current user SID/TS session under the exclusive OS file lock.
func (s *OneShotStore) Revoke(tokenID string, allowAlreadyRemoved bool) error {
	if s == nil || strings.TrimSpace(s.DataRoot) == "" || strings.TrimSpace(tokenID) == "" {
		return errors.New("data_root and token_id are required to revoke one-shot token")
	}
	unlock, err := s.lock()
	if err != nil {
		return fmt.Errorf("lock one-shot token store: %w", err)
	}
	defer unlock()

	tokenID = strings.TrimSpace(tokenID)
	p := s.Path()
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) && allowAlreadyRemoved {
			return nil
		}
		return fmt.Errorf("read one-shot token record (%s): %w", p, err)
	}
	var rec OneShotTokenRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("parse one-shot token record: %w", err)
	}
	if err := validateRecordIdentity(rec, tokenID); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove one-shot token record: %w", err)
	}
	return nil
}
