package plugin

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	StateFileName      = "state.json"
	StartupSentinel    = ".startup-sentinel"
	bootDone           = "done\n"
	CurrentStateSchema = 1
)

// PluginRecord stores one plugin's versions, enablement, approvals and settings.
type PluginRecord struct {
	ApprovedRawArgsHash string                    `json:"approved_raw_args_hash,omitempty"`
	ApprovedSandbox     string                    `json:"approved_sandbox,omitempty"`
	ID                  string                    `json:"id"`
	Version             string                    `json:"version,omitempty"`
	Source              SourceKind                `json:"source,omitempty"`
	Trust               TrustLevel                `json:"trust,omitempty"`
	Enabled             bool                      `json:"enabled"`
	DevPath             string                    `json:"dev_path,omitempty"`
	ApprovedPermissions []string                  `json:"approved_permissions,omitempty"`
	ApprovedEntryHash   string                    `json:"approved_entry_hash,omitempty"`
	AppSettings         map[string]any            `json:"app_settings,omitempty"`
	VMSettings          map[string]map[string]any `json:"vm_settings,omitempty"` // driver.VMRef.Key() -> key -> val
	InstalledVersions   []string                  `json:"installed_versions,omitempty"`
	UpdatedAt           time.Time                 `json:"updated_at,omitempty"`
}

type CustomThemeScheme struct {
	ID         string            `json:"id"`
	ThemeID    string            `json:"theme_id"`
	Name       string            `json:"name"`
	Appearance string            `json:"appearance,omitempty"`
	Seeds      map[string]string `json:"seeds"`
}

// StateFile is the authoritative persisted plugin state at `<DataRoot>/plugins/state.json`.
type StateFile struct {
	Schema              int                      `json:"schema"`
	DeveloperMode       bool                     `json:"developer_mode,omitempty"`
	ActiveThemeID       string                   `json:"active_theme_id,omitempty"`
	ActiveThemePluginID string                   `json:"active_theme_plugin_id,omitempty"`
	ActiveSchemeID      string                   `json:"active_scheme_id,omitempty"`
	CustomSchemes       []CustomThemeScheme      `json:"custom_schemes,omitempty"`
	Plugins             map[string]*PluginRecord `json:"plugins"`
}

// StateStore atomically writes state.json with a .bak fallback.
type StateStore struct {
	mu  sync.Mutex
	dir string
}

func NewStateStore(pluginsDir string) *StateStore { return &StateStore{dir: pluginsDir} }
func (s *StateStore) Path() string                { return filepath.Join(s.dir, StateFileName) }

// Load initializes empty state only for missing files, never for read or parse errors.
func (s *StateStore) Load() (*StateFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Path()
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &StateFile{Schema: CurrentStateSchema, Plugins: make(map[string]*PluginRecord)}, nil
		}
		return nil, fmt.Errorf("read plugin state %s: %w", p, err)
	}
	var st StateFile
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("corrupt plugin state %s (refusing to overwrite): %w", p, err)
	}
	if st.Plugins == nil {
		st.Plugins = make(map[string]*PluginRecord)
	}
	st.Schema = cmp.Or(st.Schema, CurrentStateSchema)
	return &st, nil
}

func (s *StateStore) Save(st *StateFile) error { return s.save(st, nil) }
func (s *StateStore) save(st *StateFile, protectBackup func([]byte) ([]byte, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st == nil {
		return errors.New("nil plugin state")
	}
	if st.Plugins == nil {
		st.Plugins = make(map[string]*PluginRecord)
	}
	st.Schema = CurrentStateSchema
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	target := s.Path()
	// Abort the swap if the previous state cannot be backed up.
	if prev, err := os.ReadFile(target); err == nil {
		if protectBackup != nil {
			prev, err = protectBackup(prev)
			if err != nil {
				return fmt.Errorf("protect plugin state backup: %w", err)
			}
		}
		if err := atomicfile.Write(target+".bak", prev, 0o600); err != nil {
			return fmt.Errorf("backup plugin state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read plugin state before backup: %w", err)
	}
	return atomicfile.WriteJSON(target, st, 0o600)
}

func SentinelPath(pluginsDir string) string { return filepath.Join(pluginsDir, StartupSentinel) }
func DidLastStartupCrash(dir string) bool   { return len(scanCrashSentinels(dir, false)) != 0 }
func legacyMarker(name string) bool         { return name == StartupSentinel || name == ".startup-init" }

func scanCrashSentinels(dir string, cleanup bool) map[string][]byte {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	crashes := make(map[string][]byte)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name, path := entry.Name(), filepath.Join(dir, entry.Name())
		if legacyMarker(name) && entry.Type().IsRegular() {
			raw, err := os.ReadFile(path)
			if err != nil {
				raw = nil // Report the crash but never retire an unreadable marker.
			}
			crashes[path] = raw
		} else if strings.HasPrefix(name, StartupSentinel+".") && name != StartupSentinel+".lock" && inspectBootMarker(path, cleanup) {
			crashes[path] = nil
		}
	}
	return crashes
}

// An empty file isn't published yet. Taking its lock could race its creator.
func inspectBootMarker(path string, cleanup bool) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	if ok, _ := filelock.TrySharedLock(f); !ok {
		f.Close()
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(len(bootDone)+1)))
	filelock.Unlock(f)
	f.Close()
	done := err == nil && string(raw) == bootDone
	if cleanup && done {
		_ = os.Remove(path)
	}
	return !done
}

func (m *Manager) beginBoot() {
	if m.opts.ReadOnly || m.safeMode || m.closed || m.bootFile != nil || os.MkdirAll(m.layout.Root, 0o755) != nil {
		return
	}
	path := SentinelPath(m.layout.Root) + "." + rand.Text()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	if ok, _ := filelock.TryLock(f); ok {
		if _, err := f.WriteString("booting\n"); err == nil {
			m.bootFile = f
			return
		}
	}
	f.Close()
	_ = os.Remove(path)
}

// Write done before releasing the lock: Windows may defer deletion.
func (m *Manager) releaseOwnBootMarker(done bool) {
	f := m.bootFile
	if f == nil {
		return
	}
	m.bootFile = nil
	if done {
		_, _ = f.WriteAt([]byte(bootDone), 0)
		_ = f.Truncate(int64(len(bootDone)))
	}
	filelock.Unlock(f)
	f.Close()
	if done {
		_ = os.Remove(f.Name())
	}
}
