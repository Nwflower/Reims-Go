package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

// MultiKindStateFile stores per-kind active runtime selections separately from
// reims-go.json so older releases writing reims-go.json cannot wipe non-default
// runtime kind selections.
const MultiKindStateFile = "runtimes-state.json"

const multiKindStateVersion = 1

var errCorruptMultiKindState = errors.New("corrupt " + MultiKindStateFile)

// MultiKindState records the active runtime commit per kind alongside the last
// legacy reims-go.json ActiveRuntime scalar observed when saving.
type MultiKindState struct {
	Version          int               `json:"version"`
	ActiveByKind     map[string]string `json:"active_by_kind,omitempty"`
	LastLegacyActive string            `json:"last_legacy_active,omitempty"`
}

func multiKindStatePath(cfg *config.Config) string {
	if cfg == nil || strings.TrimSpace(cfg.DataRoot) == "" {
		return ""
	}
	return filepath.Join(cfg.DataRoot, MultiKindStateFile)
}

// ActiveForKind returns the stored selection for kind (or "" when none).
func (s MultiKindState) ActiveForKind(kind string) string {
	if kind == "" {
		kind = DefaultKind
	}
	for k, v := range s.ActiveByKind {
		if strings.EqualFold(k, kind) {
			return v
		}
	}
	return ""
}

// SetActiveForKind records commit for kind on a deep-copied map.
func (s *MultiKindState) SetActiveForKind(kind, commit string) {
	if kind == "" {
		kind = DefaultKind
	}
	next := make(map[string]string, len(s.ActiveByKind)+1)
	for k, v := range s.ActiveByKind {
		if !strings.EqualFold(k, kind) {
			next[k] = v
		}
	}
	if strings.TrimSpace(commit) != "" {
		next[kind] = strings.TrimSpace(commit)
	}
	s.ActiveByKind = next
	if strings.EqualFold(kind, DefaultKind) {
		s.LastLegacyActive = strings.TrimSpace(commit)
	}
}

// LoadMultiKindState reads runtimes-state.json and arbitrates conflicts against
// cfg.ActiveRuntime from reims-go.json:
//   - If an older client changed reims-go.json's active_runtime relative to
//     LastLegacyActive, DefaultKind follows cfg.ActiveRuntime.
//   - If an older client only saved unrelated preferences (active_runtime did
//     not change), all non-default kind selections are preserved intact.
func LoadMultiKindState(cfg *config.Config) (MultiKindState, error) {
	state := MultiKindState{
		Version:      multiKindStateVersion,
		ActiveByKind: map[string]string{},
	}
	legacy := ""
	if cfg != nil {
		legacy = strings.TrimSpace(cfg.ActiveRuntime)
	}
	path := multiKindStatePath(cfg)
	if path == "" {
		if legacy != "" {
			state.ActiveByKind[DefaultKind] = legacy
			state.LastLegacyActive = legacy
		}
		return state, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if legacy != "" {
			state.ActiveByKind[DefaultKind] = legacy
			state.LastLegacyActive = legacy
		}
		return state, nil
	}
	if err != nil {
		return state, err
	}
	var disk MultiKindState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return state, fmt.Errorf("%w: %v", errCorruptMultiKindState, err)
	}
	state.ActiveByKind = make(map[string]string, len(disk.ActiveByKind)+1)
	maps.Copy(state.ActiveByKind, disk.ActiveByKind)
	state.LastLegacyActive = strings.TrimSpace(disk.LastLegacyActive)

	if legacy != state.LastLegacyActive {
		// An older client switched or cleared the legacy default runtime.
		state.SetActiveForKind(DefaultKind, legacy)
	} else if state.ActiveForKind(DefaultKind) == "" && legacy != "" {
		state.SetActiveForKind(DefaultKind, legacy)
	}
	return state, nil
}

// SaveMultiKindState atomically writes runtimes-state.json. Only DefaultKind
// is projected to LastLegacyActive; non-default kinds never pollute legacy
// reims-go.json scalar fields.
func SaveMultiKindState(cfg *config.Config, state MultiKindState) error {
	path := multiKindStatePath(cfg)
	if path == "" {
		return nil
	}
	out := MultiKindState{
		Version:          multiKindStateVersion,
		ActiveByKind:     make(map[string]string, len(state.ActiveByKind)),
		LastLegacyActive: state.ActiveForKind(DefaultKind),
	}
	for k, v := range state.ActiveByKind {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out.ActiveByKind[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicfile.Write(path, raw, 0o644)
}

func quarantineCorruptMultiKindState(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	base := fmt.Sprintf("%s.corrupt-%s", path, stamp)
	for i := 0; i < 100; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			if err := atomicfile.Write(candidate, raw, 0o644); err != nil {
				return "", err
			}
			return candidate, nil
		}
	}
	return "", fmt.Errorf("unable to allocate backup name for %s", path)
}

// syncDefaultKindStateLocked updates runtimes-state.json after reims-go.json
// has been committed. Any failure or corrupt-file recovery is returned as a
// non-fatal warning so legacy activation stays committed while LoadMultiKindState
// arbitrates against reims-go.json on subsequent reads.
func syncDefaultKindStateLocked(cfg *config.Config, activeDefault string) error {
	state, err := LoadMultiKindState(cfg)
	if err != nil {
		if !errors.Is(err, errCorruptMultiKindState) {
			return fmt.Errorf("preserve unreadable %s: %w", MultiKindStateFile, err)
		}
		path := multiKindStatePath(cfg)
		backupPath, rerr := quarantineCorruptMultiKindState(path)
		if rerr != nil {
			return fmt.Errorf("preserve corrupt %s (backup failed: %v): %w", MultiKindStateFile, rerr, err)
		}
		rebuilt := MultiKindState{Version: multiKindStateVersion, ActiveByKind: map[string]string{}}
		rebuilt.SetActiveForKind(DefaultKind, activeDefault)
		if serr := SaveMultiKindState(cfg, rebuilt); serr != nil {
			return fmt.Errorf("corrupt %s backed up to %s, but rebuild failed: %w", MultiKindStateFile, filepath.Base(backupPath), serr)
		}
		return fmt.Errorf("corrupt %s backed up to %s and rebuilt for default runtime", MultiKindStateFile, filepath.Base(backupPath))
	}
	state.SetActiveForKind(DefaultKind, activeDefault)
	if err := SaveMultiKindState(cfg, state); err != nil {
		return fmt.Errorf("sync %s: %w", MultiKindStateFile, err)
	}
	return nil
}

// ActivateForKind selects commit as the active runtime for kind.
// For DefaultKind, this delegates to Activate (which updates reims-go.json,
// QEMU ASLR policy, and runtimes-state.json). For non-default kinds, selection
// is persisted exclusively in runtimes-state.json so legacy reims-go.json stays
// downgrade-compatible.
func ActivateForKind(ctx context.Context, cfg *config.Config, kind, commit string, warn func(error)) error {
	kind = strings.TrimSpace(kind)
	if kind == "" || strings.EqualFold(kind, DefaultKind) {
		return Activate(ctx, cfg, commit, warn)
	}
	want := strings.TrimSpace(commit)
	if want == "" {
		return fmt.Errorf("%w: %s", ErrNotFound, commit)
	}
	unlock, err := LockSelection(ctx, cfg.RuntimesDir())
	if err != nil {
		return err
	}
	defer unlock()
	return activateKindLocked(ctx, cfg, kind, want)
}

func activateKindLocked(ctx context.Context, cfg *config.Config, kind, want string) error {
	release, err := lockRuntimeDirectoriesContext(ctx, cfg.RuntimesDir())
	if err != nil {
		return err
	}
	defer release()

	current := *cfg
	if err := RefreshSelection(&current); err != nil {
		return err
	}
	list, err := ListByKind(&current, kind)
	if err != nil {
		return err
	}
	var matched string
	for _, item := range list {
		if item.Commit == want || strings.EqualFold(item.Kind+"/"+item.Commit, want) {
			matched = item.Commit
			break
		}
	}
	if matched == "" {
		return fmt.Errorf("%w: %s/%s", ErrNotFound, kind, want)
	}
	state, err := LoadMultiKindState(&current)
	if err != nil {
		return err
	}
	state.SetActiveForKind(kind, matched)
	return SaveMultiKindState(&current, state)
}

func validateKindRequiredFiles(bundleDir string, spec KindSpec, registered bool) error {
	required := spec.RequiredFiles
	if !spec.Builtin && !spec.standalone && !registered {
		return fmt.Errorf("runtime kind %q is not registered; enable its plugin before importing", spec.Kind)
	}
	if len(required) == 0 {
		return nil
	}
	realBundle, err := filepath.EvalSymlinks(bundleDir)
	if err != nil {
		return err
	}
	for _, rel := range required {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		fp, err := resolveContainedPath(realBundle, rel)
		if err != nil && goruntime.GOOS != "windows" && strings.HasSuffix(strings.ToLower(rel), ".exe") {
			if alt, altErr := resolveContainedPath(realBundle, rel[:len(rel)-4]); altErr == nil {
				fp, err = alt, nil
			}
		}
		if err != nil {
			return fmt.Errorf("runtime kind %q required file %q: %w", spec.Kind, rel, err)
		}
		info, err := os.Stat(fp)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("runtime kind %q missing required file %q", spec.Kind, rel)
		}
		if info.Size() == 0 {
			return fmt.Errorf("runtime kind %q required file %q is empty", spec.Kind, rel)
		}
	}
	return nil
}

func readManifest(path string) (Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	return decodeManifest(raw)
}

type manifestCapabilities struct {
	declared bool
	values   []string
}

func (c *manifestCapabilities) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	// The old key check was case-sensitive, but the field itself used v1
	// matching and last-value semantics. Track both in the same decode.
	c.declared = c.declared || dec.StackPointer() == "/capabilities"
	return jsonv2.UnmarshalDecode(dec, &c.values)
}

func decodeManifest(raw []byte) (Manifest, error) {
	var doc struct {
		Manifest
		Caps manifestCapabilities `json:"capabilities"`
	}
	if err := jsonv2.Unmarshal(bytes.TrimPrefix(raw, []byte("\uFEFF")), &doc, json.DefaultOptionsV1()); err != nil {
		return doc.Manifest, err
	}
	if doc.Caps.declared {
		doc.Capabilities = doc.Caps.values
	} else {
		doc.Capabilities = legacyCapabilities(doc.Manifest)
	}
	return doc.Manifest, nil
}
