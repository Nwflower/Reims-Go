package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
)

type Manifest struct {
	SchemaVersion int               `json:"schema_version"`
	Name          string            `json:"name"`
	Platform      string            `json:"platform"`
	UpstreamRepo  string            `json:"upstream_repo"`
	Commit        string            `json:"commit"`
	FullCommit    string            `json:"full_commit"`
	QemuVersion   string            `json:"qemu_version"`
	UtilVersion   string            `json:"util_version"`
	BuiltAt       string            `json:"built_at"`
	FileCount     int               `json:"file_count"`
	DLLCount      int               `json:"dll_count"`
	RawBytes      ByteCount         `json:"raw_bytes"`
	SHA256        map[string]string `json:"sha256"`

	// Schema 2 provenance fields: upstream commits, applied patches, build channel, and source archive.
	VendorQemuCommit string  `json:"vendor_qemu_commit,omitempty"`
	SuspendCompatID  string  `json:"suspend_compat_id,omitempty"`
	UtilCommit       string  `json:"util_commit,omitempty"`
	MetalCommit      string  `json:"metal2vulkan_commit,omitempty"`
	Patches          []Patch `json:"patches,omitempty"`
	Channel          string  `json:"channel,omitempty"`        // channel at build time: alpha (older packages: candidate)
	SourcePackage    string  `json:"source_package,omitempty"` // file name of the matching source archive

	// Schema 2+ plugin runtime extensions.
	Kind         string   `json:"kind,omitempty"`         // defaults to "reims-vgpu"
	RuntimeAPI   string   `json:"runtime_api,omitempty"`  // CLI/driver contract version, e.g. "1.0.0"
	Capabilities []string `json:"capabilities,omitempty"` // explicit feature/patch capability IDs
	License      string   `json:"license,omitempty"`      // SPDX or license summary
	Publisher    string   `json:"publisher,omitempty"`    // official or third-party publisher
	Origin       string   `json:"origin,omitempty"`       // "official" | "third-party"
}

// ByteCount unmarshals integer byte counts as well as whole-number JSON floats
// emitted by older PowerShell runtime packaging scripts.
type ByteCount int64

func (b *ByteCount) UnmarshalJSON(data []byte) error {
	var f float64
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	*b = ByteCount(f)
	return nil
}

// Patch is one local patch applied on top of upstream.
type Patch struct {
	Name   string `json:"name"`
	Target string `json:"target"` // e.g. "vendor/qemu"
	SHA256 string `json:"sha256"`
}

type Installed struct {
	Kind          string `json:"kind,omitempty"`
	Commit        string `json:"commit"`
	BundledWith   string `json:"bundled_with,omitempty"`
	providesWire2 bool
	Dir           string   `json:"dir"`
	Active        bool     `json:"active"`
	Manifest      Manifest `json:"manifest"`
	Spec          KindSpec `json:"-"`
}

func specForKind(kind string) KindSpec {
	spec, _ := NewKindRegistry().Get(kind)
	if spec.Kind == "" {
		spec.Kind = kind
	}
	return spec
}

func executablePath(dir, subdir, name string) string {
	if name == "" {
		return ""
	}
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	return filepath.Join(dir, subdir, name)
}

func (r Installed) runtimeSpec() KindSpec {
	if r.Spec.Kind != "" || r.Spec.ControlExecutable != "" {
		return r.Spec
	}
	kind := r.Kind
	if kind == "" {
		kind = r.Manifest.EffectiveKind()
	}
	return specForKind(kind)
}
func (r Installed) ControlPath() string {
	return executablePath(r.Dir, "bin", r.runtimeSpec().ControlExecutable)
}
func (r Installed) UtilityPath() string {
	return executablePath(r.Dir, "bin", r.runtimeSpec().UtilityExecutable)
}

// ReimsCtlPath and ReimsUtilPath are compatibility wrappers for the built-in driver.
func (r Installed) ReimsCtlPath() string  { return r.ControlPath() }
func (r Installed) ReimsUtilPath() string { return r.UtilityPath() }

func (r Installed) QemuPath() string {
	name := "qemu-system-x86_64"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(r.Dir, "qemu", "bin", name)
}

func (r Installed) QemuImgPath() string {
	name := "qemu-img"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(r.Dir, "qemu", "bin", name)
}

// List returns all valid portable runtimes installed under cfg.RuntimesDir().
// Legacy layout `runtimes/<commit>/` is treated as kind "reims-vgpu" (zero
// migration); additional runtime kinds live under `runtimes/<kind>/<version>/`.
func List(cfg *config.Config) ([]Installed, error) {
	entries, err := os.ReadDir(cfg.RuntimesDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Installed
	for _, e := range entries {
		if !e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		dir := filepath.Join(cfg.RuntimesDir(), e.Name())
		if m, err := readManifest(filepath.Join(dir, "manifest.json")); err == nil {
			commit := m.Commit
			if commit == "" {
				commit = e.Name()
			}
			kind := m.EffectiveKind()
			out = append(out, Installed{
				Kind:     kind,
				Commit:   commit,
				Dir:      dir,
				Active:   (specForKind(kind).Builtin && commit == cfg.ActiveRuntime) || kind+"/"+commit == cfg.ActiveRuntime,
				Manifest: m,
				Spec:     specForKind(kind),
			})
			continue
		}
		// Check nested kind directory: runtimes/<kind>/<version>/manifest.json
		subEntries, subErr := os.ReadDir(dir)
		if subErr != nil {
			continue
		}
		for _, sub := range subEntries {
			if !sub.IsDir() || strings.HasSuffix(sub.Name(), ".tmp") {
				continue
			}
			subDir := filepath.Join(dir, sub.Name())
			m, err := readManifest(filepath.Join(subDir, "manifest.json"))
			if err != nil {
				continue
			}
			commit := m.Commit
			if commit == "" {
				commit = sub.Name()
			}
			kind := m.EffectiveKind()
			if m.Kind == "" {
				kind = e.Name()
				m.Kind = kind
			}
			out = append(out, Installed{
				Kind:     kind,
				Commit:   commit,
				Dir:      subDir,
				Active:   (specForKind(kind).Builtin && commit == cfg.ActiveRuntime) || (kind+"/"+commit) == cfg.ActiveRuntime,
				Manifest: m,
				Spec:     specForKind(kind),
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Manifest.BuiltAt > out[j].Manifest.BuiltAt
	})
	return releasedWire2().addRuntimes(cfg, out), nil
}

// ResolveActive returns the currently active installed reims-vgpu runtime.
func ResolveActive(cfg *config.Config) (*Installed, error) {
	return ResolveForKind(cfg, DefaultKind)
}

var (
	ErrNotFound       = errors.New("runtime not found")
	ErrRemoveActive   = errors.New("cannot remove active runtime")
	ErrRuntimeInUse   = errors.New("runtime files are in use")
	ErrBundledRuntime = errors.New("this runtime is included in another installed runtime")
)

// Remove deletes an installed non-active portable runtime directory from
// cfg.RuntimesDir(). It renames the directory to a .tmp sibling first so an
// open executable/DLL handle on Windows aborts cleanly without leaving a
// half-deleted runtime behind.
func Remove(cfg *config.Config, commit string) (*Installed, error) {
	want := strings.TrimSpace(commit)
	if want == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, commit)
	}
	if _, err := os.Stat(cfg.RuntimesDir()); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, want)
	}
	release, err := lockRuntimeDirectories(cfg.RuntimesDir())
	if err != nil {
		return nil, err
	}
	defer release()
	// Activation takes the same directory lock. Include any selection published
	// while this process waited, and leave both runtimes intact upon read errors.
	current := *cfg
	if err := RefreshSelection(&current); err != nil {
		return nil, err
	}
	list, err := List(&current)
	if err != nil {
		return nil, err
	}
	var match *Installed
	for i := range list {
		item := list[i]
		if item.Commit == want || (item.Kind+"/"+item.Commit) == want {
			if match == nil || item.Spec.Builtin {
				cp := item
				match = &cp
			}
		}
	}
	if match == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, want)
	}
	if match.BundledWith != "" {
		return nil, fmt.Errorf("%w: %s", ErrBundledRuntime, match.BundledWith)
	}
	selected := strings.TrimPrefix(current.ActiveRuntime, DefaultKind+"/")
	if match.Active || (match.Kind == DefaultKind && (selected == match.Commit || selected == match.Commit+wire2Suffix)) {
		return nil, fmt.Errorf("%w: %s", ErrRemoveActive, match.Commit)
	}
	// Removing files does not execute a runtime. Use the inventory and saved
	// selection so that damage in an unrelated installation cannot prevent removal.
	active := lookupSelection(list, current.ActiveRuntime)
	if active == nil || active.Kind != DefaultKind {
		active = fallbackRuntime(list, DefaultKind, current.ActiveRuntime)
	}
	if active != nil && (samePath(active.Dir, match.Dir) || active.BundledWith == match.Commit && match.Kind == DefaultKind) {
		return nil, fmt.Errorf("%w: %s", ErrRemoveActive, match.Commit)
	}
	baseAbs, err := filepath.Abs(cfg.RuntimesDir())
	if err != nil {
		return nil, err
	}
	dirAbs, err := filepath.Abs(match.Dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(baseAbs, dirAbs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("refusing to remove directory outside runtimes root: %s", match.Dir)
	}
	if err := recoverReplacement(dirAbs, match.Kind); err != nil {
		return nil, err
	}
	staging := fmt.Sprintf("%s.%d.tmp", dirAbs, time.Now().UnixNano())
	if err := os.Rename(dirAbs, staging); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRuntimeInUse, err)
	}
	if err := os.RemoveAll(staging); err != nil {
		_ = os.Rename(staging, dirAbs)
		return nil, fmt.Errorf("%w: %v", ErrRuntimeInUse, err)
	}
	verifiedWire2Trees.Delete(dirAbs)
	verifiedWire2Trees.Delete(filepath.Join(dirAbs, "compat", "wire2"))
	return match, nil
}

func samePath(a, b string) bool {
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
	}
	return filepath.Clean(aa) == filepath.Clean(bb)
}

// BuildChildEnv returns an environment isolated under cfg.DataRoot for invoking runtime tools.
func BuildChildEnv(cfg *config.Config, rt Installed) []string {
	binDir := filepath.Join(rt.Dir, "bin")
	tmpDir := cfg.TempDir()
	_ = os.MkdirAll(tmpDir, 0o755)
	// Redirect TEMP/TMP/TMPDIR into DataRoot so QEMU's snapshot=on temporary
	// overlay does not write into C:\Users\<non-ASCII>\AppData\Local\Temp
	// (MinGW QEMU's open() fails with ENOENT on non-ASCII Windows usernames).
	overrides := map[string]string{
		"XDG_CONFIG_HOME": cfg.XDGConfigDir(),
		"XDG_DATA_HOME":   cfg.XDGDataDir(),
		"XDG_CACHE_HOME":  cfg.XDGCacheDir(),
		"TEMP":            tmpDir,
		"TMP":             tmpDir,
		"TMPDIR":          tmpDir,
	}
	if envName := rt.runtimeSpec().ControlQemuEnv; envName != "" {
		overrides[envName] = rt.QemuPath()
	}
	if rt.BundledWith != "" {
		overrides["REIMS_CTL_UTIL"] = rt.ReimsUtilPath()
	}
	host.ConfigureVulkanDrivers()
	env := os.Environ()
	out := make([]string, 0, len(env)+len(overrides))
	seenPath := false
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		if strings.EqualFold(k, "PATH") {
			out = append(out, k+"="+binDir+string(os.PathListSeparator)+v)
			seenPath = true
			continue
		}
		skip := false
		for ok := range overrides {
			if strings.EqualFold(k, ok) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	if !seenPath {
		out = append(out, "PATH="+binDir)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func lockRuntimeDirectories(runtimesDir string) (func(), error) {
	return lockRuntimeDirectoriesContext(context.Background(), runtimesDir)
}

func lockRuntimeDirectoriesContext(ctx context.Context, runtimesDir string) (func(), error) {
	if err := os.MkdirAll(runtimesDir, 0o755); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return filelock.Acquire(ctx, filepath.Join(runtimesDir, ".reims-go-runtime.lock"), 0)
}

const replaceSuffix = ".replace.tmp"

var errUnknownBackup = errors.New("unrecognized runtime replacement backup")

// recoverReplacement runs under the directory lock.
func recoverReplacement(final, kind string) error {
	backup := final + replaceSuffix
	info, err := os.Lstat(backup)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	id := filepath.Base(final)
	matches := func(dir string, info os.FileInfo) bool {
		if !info.IsDir() || wire2Redirect(info) {
			return false
		}
		receipt := filepath.Join(dir, "manifest.json")
		fi, err := os.Lstat(receipt)
		if err != nil || !fi.Mode().IsRegular() || wire2Redirect(fi) {
			return false
		}
		m, err := readManifest(receipt)
		return err == nil && m.Commit == id && (m.Kind == "" || m.EffectiveKind() == kind)
	}
	if !isSafeRuntimeSegment(id) || !matches(backup, info) {
		return fmt.Errorf("%w: %s", errUnknownBackup, backup)
	}
	info, err = os.Lstat(final)
	if errors.Is(err, os.ErrNotExist) {
		return os.Rename(backup, final)
	}
	if err != nil {
		return err
	}
	if !matches(final, info) {
		return fmt.Errorf("%w: conflicting destination %s", errUnknownBackup, final)
	}
	return os.RemoveAll(backup)
}

// RecoverReplacements runs at writable discovery, before resolving the active selection.
func RecoverReplacements(root string) error {
	visit := func(apply func(string, string) error) error {
		entries, err := os.ReadDir(root)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		check := func(parent, kind string, e os.DirEntry) error {
			id, ok := strings.CutSuffix(e.Name(), replaceSuffix)
			if !ok || !e.IsDir() || id == "." || !isSafeRuntimeSegment(id) {
				return nil
			}
			return apply(filepath.Join(parent, id), kind)
		}
		for _, e := range entries {
			if err := check(root, DefaultKind, e); err != nil {
				return err
			}
			if !e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") || !isSafeRuntimeSegment(e.Name()) {
				continue
			}
			dir := filepath.Join(root, e.Name())
			info, err := e.Info()
			if err != nil || wire2Redirect(info) {
				continue
			}
			if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
				continue
			}
			children, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, child := range children {
				if err := check(dir, e.Name(), child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	pending := errors.New("replacement backup present")
	err := visit(func(string, string) error { return pending })
	if err != pending {
		return err
	}
	release, err := lockRuntimeDirectories(root)
	if err != nil {
		return err
	}
	defer release()
	return visit(func(final, kind string) error {
		err := recoverReplacement(final, kind)
		if errors.Is(err, errUnknownBackup) {
			return nil
		}
		return err
	})
}

// replaceRuntimeDirectory publishes an already verified bundle. The caller
// holds the runtime directory lock. List ignores the backup's .tmp suffix.
func replaceRuntimeDirectory(bundleDir, finalDir string) error {
	backupDir := finalDir + replaceSuffix
	_, finalErr := os.Lstat(finalDir)
	hadRuntime := finalErr == nil
	if !hadRuntime && !errors.Is(finalErr, os.ErrNotExist) {
		return fmt.Errorf("inspect installed runtime: %w", finalErr)
	}

	if hadRuntime {
		if err := os.Rename(finalDir, backupDir); err != nil {
			return fmt.Errorf("%w: move installed runtime to backup: %w", ErrRuntimeInUse, err)
		}
	}
	if err := os.Rename(bundleDir, finalDir); err != nil {
		activateErr := fmt.Errorf("activate runtime dir: %w", err)
		if hadRuntime {
			if restoreErr := os.Rename(backupDir, finalDir); restoreErr != nil {
				return errors.Join(activateErr, fmt.Errorf("restore previous runtime from %s: %w", backupDir, restoreErr))
			}
		}
		return activateErr
	}
	if hadRuntime {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

// isSafeRuntimeSegment guards filepath.Join + os.RemoveAll against manifest
// path traversal in kind or commit.
func isSafeRuntimeSegment(s string) bool {
	if len(s) == 0 || len(s) > 64 || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func readManifest(path string) (Manifest, error) {
	var m Manifest
	raw, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	// Strip UTF-8 BOM if written by Windows PowerShell Set-Content -Encoding utf8.
	raw = []byte(strings.TrimPrefix(string(raw), "\uFEFF"))
	if err = json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	var keys map[string]json.RawMessage
	if err = json.Unmarshal(raw, &keys); err != nil {
		return m, err
	}
	if _, declared := keys["capabilities"]; !declared {
		m.Capabilities = legacyCapabilities(m)
	}
	return m, nil
}
