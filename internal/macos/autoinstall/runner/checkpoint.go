package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var checkpointMu sync.Mutex

// Checkpoint stores non-sensitive run progress so auto-install can resume
// cleanly across restarts or paused_for_user interventions.
// Passwords and raw screenshots are NEVER persisted.
type Checkpoint struct {
	Version                 int       `json:"version"`
	VM                      string    `json:"vm"`
	Stage                   string    `json:"stage"`
	Status                  string    `json:"status"`
	Message                 string    `json:"message,omitempty"`
	PauseReason             string    `json:"pause_reason,omitempty"`
	UnknownPageSummary      string    `json:"unknown_page_summary,omitempty"`
	MatchedRules            []string  `json:"matched_rules,omitempty"`
	FinishInstallDone       bool      `json:"finish_install_done,omitempty"`
	ProvisionFallbackNeeded bool      `json:"provision_fallback_needed,omitempty"`
	Config                  RunConfig `json:"config"`
	StartedAt               time.Time `json:"started_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}

func checkpointPath(dataDir, vmKey string) string {
	safe := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_").Replace(strings.TrimSpace(vmKey))
	if safe == "" {
		safe = "default"
	}
	return filepath.Join(dataDir, "runs", safe+".json")
}

func saveCheckpoint(dataDir string, cp Checkpoint) error {
	checkpointMu.Lock()
	defer checkpointMu.Unlock()
	return saveCheckpointLocked(dataDir, cp)
}

func saveCheckpointLocked(dataDir string, cp Checkpoint) error {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(cp.VM) == "" {
		return nil
	}
	cp.Version = 1
	cp.UpdatedAt = time.Now().UTC()
	path := checkpointPath(dataDir, cp.VM)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cp-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// LoadCheckpoint loads an existing run checkpoint for vmKey if present.
func LoadCheckpoint(dataDir, vmKey string) (Checkpoint, bool) {
	checkpointMu.Lock()
	defer checkpointMu.Unlock()
	return loadCheckpointLocked(dataDir, vmKey)
}

func loadCheckpointLocked(dataDir, vmKey string) (Checkpoint, bool) {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(vmKey) == "" {
		return Checkpoint{}, false
	}
	raw, err := os.ReadFile(checkpointPath(dataDir, vmKey))
	if err != nil {
		return Checkpoint{}, false
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil || cp.VM == "" {
		return Checkpoint{}, false
	}
	return cp, true
}

// MarkCheckpointStopped transitions a persisted running/paused checkpoint on
// disk to StatusStopped so a restarted host never gets stuck reporting a
// dead run as active.
func MarkCheckpointStopped(dataDir, vmKey, message string) error {
	if strings.TrimSpace(message) == "" {
		message = "Stopped by user"
	}
	return MarkCheckpointOutcome(dataDir, vmKey, StatusStopped, "", message)
}

// MarkCheckpointOutcome transitions an active (running/paused) checkpoint on
// disk to a terminal status with a pause reason and user-visible message.
func MarkCheckpointOutcome(dataDir, vmKey, status, pauseReason, message string) error {
	checkpointMu.Lock()
	defer checkpointMu.Unlock()
	cp, ok := loadCheckpointLocked(dataDir, vmKey)
	if !ok {
		return nil
	}
	if cp.Status != StatusRunning && cp.Status != StatusPausedForUser {
		return nil
	}
	cp.Status = status
	cp.PauseReason = strings.TrimSpace(pauseReason)
	if strings.TrimSpace(message) != "" {
		cp.Message = strings.TrimSpace(message)
	}
	return saveCheckpointLocked(dataDir, cp)
}

// RedactDiagnosticText removes user names and sensitive tokens before exposing
// an unknown-page text summary for copying or bug reports.
func RedactDiagnosticText(raw string, cfg RunConfig) string {
	out := strings.TrimSpace(raw)
	for _, secret := range []string{cfg.FullName, cfg.AccountName} {
		s := strings.TrimSpace(secret)
		if len(s) >= 2 {
			out = replaceCaseInsensitive(out, s, "<user>")
		}
	}
	return truncateUTF8(out, 1200)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func replaceCaseInsensitive(s, old, repl string) string {
	if old == "" {
		return s
	}
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(old))
	if err != nil {
		return strings.ReplaceAll(s, old, repl)
	}
	return re.ReplaceAllLiteralString(s, repl)
}
