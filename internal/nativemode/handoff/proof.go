package handoff

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const handoffProofSchema = 1

// HandoffProof is a short-lived, single-use admission artifact emitted by the
// Wails cold-start handoff gate after freezing launches, draining in-flight
// starts, and confirming zero running VMs across all drivers.
type HandoffProof struct {
	Schema               int    `json:"schema"`
	Nonce                string `json:"nonce"`
	DataRoot             string `json:"data_root"`
	UserSID              string `json:"user_sid"`
	TSSessionID          uint32 `json:"ts_session_id"`
	WailsPID             uint32 `json:"wails_pid"`
	WailsCreateTime100ns int64  `json:"wails_create_time_100ns"`
	IssuedAtUnixNano     int64  `json:"issued_at_unix_nano"`
	ExpiresAtUnixNano    int64  `json:"expires_at_unix_nano"`
}

// WriteHandoffProof atomically persists a single-use HandoffProof under
// <dataRoot>/native-mode/handoff-proof-<nonce>.json.
func WriteHandoffProof(dataRoot string, wailsPID uint32, wailsCreateTime100ns int64, ttl time.Duration) (string, HandoffProof, error) {
	root := filepath.Clean(strings.TrimSpace(dataRoot))
	if root == "" || root == "." {
		return "", HandoffProof{}, fmt.Errorf("%w: empty data root", ErrUnauthorizedLaunch)
	}
	if wailsPID == 0 || wailsCreateTime100ns <= 0 {
		return "", HandoffProof{}, fmt.Errorf("%w: missing verified Wails process identity", ErrUnauthorizedLaunch)
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", HandoffProof{}, fmt.Errorf("generate handoff nonce: %w", err)
	}
	nonce := hex.EncodeToString(raw[:])
	now := time.Now()
	proof := HandoffProof{
		Schema:               handoffProofSchema,
		Nonce:                nonce,
		DataRoot:             root,
		UserSID:              journal.CurrentUserSID(),
		TSSessionID:          journal.CurrentTSSessionID(),
		WailsPID:             wailsPID,
		WailsCreateTime100ns: wailsCreateTime100ns,
		IssuedAtUnixNano:     now.UnixNano(),
		ExpiresAtUnixNano:    now.Add(ttl).UnixNano(),
	}
	dir := filepath.Join(root, "native-mode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", HandoffProof{}, err
	}
	path := filepath.Join(dir, "handoff-proof-"+nonce[:16]+".json")
	data, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		return "", HandoffProof{}, err
	}
	if err := atomicfile.Write(path, data, 0o600); err != nil {
		return "", HandoffProof{}, err
	}
	return path, proof, nil
}

// ConsumeHandoffProof validates path as an unexpired, owner-matched,
// single-use Wails handoff admission proof and deletes it so it cannot be
// replayed. Any verification failure fails closed with ErrUnauthorizedLaunch.
func ConsumeHandoffProof(path, expectedDataRoot string) (HandoffProof, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return HandoffProof{}, fmt.Errorf("%w: --handoff-proof is required", ErrUnauthorizedLaunch)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return HandoffProof{}, fmt.Errorf("%w: read proof: %v", ErrUnauthorizedLaunch, err)
	}
	// Consume single-use proof immediately to prevent replay even on concurrent starts.
	if err := os.Remove(path); err != nil {
		return HandoffProof{}, fmt.Errorf("%w: consume proof: %v", ErrUnauthorizedLaunch, err)
	}
	var proof HandoffProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		return HandoffProof{}, fmt.Errorf("%w: decode proof: %v", ErrUnauthorizedLaunch, err)
	}
	if proof.Schema != handoffProofSchema || len(proof.Nonce) != 64 {
		return HandoffProof{}, fmt.Errorf("%w: invalid proof schema or nonce", ErrUnauthorizedLaunch)
	}
	wantRoot := filepath.Clean(strings.TrimSpace(expectedDataRoot))
	gotRoot := filepath.Clean(strings.TrimSpace(proof.DataRoot))
	if wantRoot == "" || !strings.EqualFold(wantRoot, gotRoot) {
		return HandoffProof{}, fmt.Errorf("%w: data_root mismatch", ErrUnauthorizedLaunch)
	}
	if curSID := journal.CurrentUserSID(); curSID == "" || proof.UserSID != curSID {
		return HandoffProof{}, fmt.Errorf("%w: user SID mismatch", ErrUnauthorizedLaunch)
	}
	if runtime.GOOS == "windows" {
		curTS := journal.CurrentTSSessionID()
		if curTS == 0 || proof.TSSessionID == 0 || proof.TSSessionID != curTS {
			return HandoffProof{}, fmt.Errorf("%w: Windows TS session mismatch", ErrUnauthorizedLaunch)
		}
	}
	if proof.WailsPID == 0 || proof.WailsCreateTime100ns <= 0 {
		return HandoffProof{}, fmt.Errorf("%w: missing Wails PID/create_time", ErrUnauthorizedLaunch)
	}
	if time.Now().UnixNano() > proof.ExpiresAtUnixNano {
		return HandoffProof{}, fmt.Errorf("%w: handoff proof expired", ErrUnauthorizedLaunch)
	}
	return proof, nil
}
