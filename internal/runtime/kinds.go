package runtime

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

var (
	reRuntimeKind    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	reRuntimeEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

var ErrNoActiveRuntime = errors.New("no active runtime installed")

const (
	// DefaultKind is the built-in macOS vGPU runtime kind.
	DefaultKind = "reims-vgpu"
	// StambhaKind is a standalone ARM64 macOS preview runtime.
	StambhaKind = "stambha-hosted"
	// FyRunKind is the WHP/KVM-backed Rust virtualization engine runtime kind (D7).
	FyRunKind = "fyrun"
	// DefaultRuntimeAPI is the baseline CLI/output contract version for reims-vgpu.
	DefaultRuntimeAPI = "1.0.0"
	// FyRunRuntimeAPI is the baseline JSON-lines control plane API version for fyrun.
	FyRunRuntimeAPI             = "1.0.0"
	FyRunMacOSCapability        = "x86-macos-q35"
	FyRunArm64MacOSCapability   = "arm64-macos-vmapple"
	FyRunArm64RestoreCapability = "arm64-macos-restore"
	WindowAspectLockCapability  = "window-aspect-lock"
)

// KindSpec describes a registered runtime kind (e.g. "reims-vgpu", "qemu-ovmf").
type KindSpec struct {
	// These policies come from the client, never from plugin metadata.
	standalone        bool               // can validate imports and recover replacements before plugins load
	perKindOnly       bool               // cannot be selected in the legacy default runtime slot
	Kind              string             `json:"kind"`
	Name              i18n.LocalizedText `json:"name,omitempty"`
	NameZh            string             `json:"name_zh"`
	NameEn            string             `json:"name_en"`
	RequiredFiles     []string           `json:"required_files,omitempty"`
	DefaultAPIVersion string             `json:"default_api_version,omitempty"`
	ControlExecutable string             `json:"control_executable,omitempty"`
	UtilityExecutable string             `json:"utility_executable,omitempty"`
	ControlQemuEnv    string             `json:"control_qemu_env,omitempty"`
	Builtin           bool               `json:"builtin,omitempty"`
	PluginID          string             `json:"plugin_id,omitempty"`
}

// KindRegistry holds all registered runtime kinds (§5.2).
type KindRegistry struct {
	mu    sync.RWMutex
	kinds map[string]KindSpec
}

var (
	defaultKindRegMu sync.RWMutex
	defaultKindReg   = NewKindRegistry()
)

// DefaultKindRegistry returns the process-wide KindRegistry synchronized by the
// active plugin registry (or a built-in-only registry before plugins initialize).
func DefaultKindRegistry() *KindRegistry {
	defaultKindRegMu.RLock()
	kr := defaultKindReg
	defaultKindRegMu.RUnlock()
	if kr == nil {
		return NewKindRegistry()
	}
	return kr
}

// SetDefaultKindRegistry installs kr as the active process-wide KindRegistry.
// Passing nil resets it to a fresh built-in-only registry.
func SetDefaultKindRegistry(kr *KindRegistry) {
	if kr == nil {
		kr = NewKindRegistry()
	}
	defaultKindRegMu.Lock()
	defaultKindReg = kr
	defaultKindRegMu.Unlock()
}

// Snapshot returns a point-in-time copy of kr so a single runtime list/resolve/
// install operation reads a consistent set of KindSpecs.
func (kr *KindRegistry) Snapshot() *KindRegistry {
	if kr == nil {
		return DefaultKindRegistry().Snapshot()
	}
	kr.mu.RLock()
	cp := make(map[string]KindSpec, len(kr.kinds))
	for k, v := range kr.kinds {
		v.RequiredFiles = append([]string(nil), v.RequiredFiles...)
		cp[k] = v
	}
	kr.mu.RUnlock()
	return &KindRegistry{kinds: cp}
}

// NewKindRegistry creates a registry pre-populated with the built-in reims-vgpu kind.
func NewKindRegistry() *KindRegistry {
	kr := &KindRegistry{
		kinds: make(map[string]KindSpec),
	}
	kr.kinds[DefaultKind] = KindSpec{
		Kind:              DefaultKind,
		Name:              i18n.LocalizedText{ZhCN: "Reims vGPU 运行时", EnUS: "Reims vGPU Runtime"},
		NameZh:            "Reims vGPU 运行时",
		NameEn:            "Reims vGPU Runtime",
		RequiredFiles:     defaultRequiredFiles(),
		DefaultAPIVersion: DefaultRuntimeAPI,
		ControlExecutable: "reims-ctl",
		UtilityExecutable: "reims-util",
		ControlQemuEnv:    "REIMS_CTL_QEMU",
		Builtin:           true,
		PluginID:          "builtin.runtime.reims-vgpu",
	}
	return kr
}

// FyRunKindSpec returns the canonical KindSpec for the fyrun runtime.
func FyRunKindSpec() KindSpec {
	return KindSpec{
		Kind:              FyRunKind,
		standalone:        true,
		Name:              i18n.LocalizedText{ZhCN: "FyRun 运行时", EnUS: "FyRun Runtime"},
		NameZh:            "FyRun 运行时",
		NameEn:            "FyRun Runtime",
		RequiredFiles:     []string{"bin/fyrun.exe"},
		DefaultAPIVersion: FyRunRuntimeAPI,
		ControlExecutable: "fyrun",
		PluginID:          "builtin.runtime.fyrun",
	}
}

// Standalone kinds remain verifiable while their plugin is disabled. Keep them
// out of the registered list until the corresponding plugin is enabled.
var standaloneKinds = map[string]KindSpec{
	FyRunKind: FyRunKindSpec(),
	StambhaKind: {
		Kind: StambhaKind, standalone: true, perKindOnly: true,
		RequiredFiles: []string{
			"bin/stambha-engine.exe",
			"qemu/bin/qemu-system-x86_64.exe",
			"qemu/bin/qemu-img.exe",
			"firmware/stambha.efi",
			"firmware/edk2-code.fd",
			"firmware/edk2-vars.fd",
		},
	},
}

func specForKindWith(kr *KindRegistry, kind string) KindSpec {
	if kr == nil {
		kr = DefaultKindRegistry()
	}
	spec, registered := kr.Get(kind)
	fallback, known := standaloneKinds[strings.ToLower(kind)]
	if !registered {
		if !known {
			return KindSpec{Kind: kind}
		}
		fallback.RequiredFiles = append([]string(nil), fallback.RequiredFiles...)
		return fallback
	}
	if known {
		spec.standalone, spec.perKindOnly = fallback.standalone, fallback.perKindOnly
		if len(spec.RequiredFiles) == 0 {
			spec.RequiredFiles = append([]string(nil), fallback.RequiredFiles...)
		}
	}
	return spec
}

func isSafeRuntimeExecutableName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.TrimSpace(name) != name {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name && !filepath.IsAbs(name) && filepath.VolumeName(name) == ""
}

func isSafeRuntimeRelPath(rel string) bool {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return true
	}
	if strings.ContainsAny(rel, `:`+"\x00") {
		return false
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	if strings.HasPrefix(norm, "/") {
		return false
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return false
		}
	}
	return filepath.IsLocal(filepath.FromSlash(norm))
}

// Register adds or updates a runtime kind.
func (kr *KindRegistry) Register(spec KindSpec) error {
	spec.Kind = strings.TrimSpace(spec.Kind)
	if spec.Kind == "" {
		return errors.New("runtime kind cannot be empty")
	}
	if !reRuntimeKind.MatchString(spec.Kind) || strings.Contains(spec.Kind, "..") {
		return fmt.Errorf("invalid runtime kind %q", spec.Kind)
	}
	spec.ControlExecutable = strings.TrimSpace(spec.ControlExecutable)
	spec.UtilityExecutable = strings.TrimSpace(spec.UtilityExecutable)
	spec.ControlQemuEnv = strings.TrimSpace(spec.ControlQemuEnv)
	if spec.ControlExecutable != "" && !isSafeRuntimeExecutableName(spec.ControlExecutable) {
		return fmt.Errorf("invalid runtime kind %q control_executable %q", spec.Kind, spec.ControlExecutable)
	}
	if spec.UtilityExecutable != "" && !isSafeRuntimeExecutableName(spec.UtilityExecutable) {
		return fmt.Errorf("invalid runtime kind %q utility_executable %q", spec.Kind, spec.UtilityExecutable)
	}
	if spec.ControlQemuEnv != "" && !reRuntimeEnvName.MatchString(spec.ControlQemuEnv) {
		return fmt.Errorf("invalid runtime kind %q control_qemu_env %q", spec.Kind, spec.ControlQemuEnv)
	}
	for _, rel := range spec.RequiredFiles {
		if !isSafeRuntimeRelPath(rel) {
			return fmt.Errorf("invalid runtime kind %q required_file %q", spec.Kind, rel)
		}
	}
	kr.mu.Lock()
	defer kr.mu.Unlock()
	if cur, exists := kr.kinds[spec.Kind]; exists {
		if cur.Builtin {
			return fmt.Errorf("cannot overwrite built-in runtime kind %q", spec.Kind)
		}
		if cur.PluginID != "" && spec.PluginID != "" && cur.PluginID != spec.PluginID {
			return fmt.Errorf("runtime kind %q is already owned by plugin %q", spec.Kind, cur.PluginID)
		}
	}
	kr.kinds[spec.Kind] = spec
	return nil
}

// Unregister removes a non-builtin runtime kind registered by pluginID.
func (kr *KindRegistry) Unregister(kind, pluginID string) {
	kr.mu.Lock()
	if cur, ok := kr.kinds[kind]; ok && !cur.Builtin && (pluginID == "" || cur.PluginID == pluginID) {
		delete(kr.kinds, kind)
	}
	kr.mu.Unlock()
}

// Get returns a registered runtime kind.
func (kr *KindRegistry) Get(kind string) (KindSpec, bool) {
	kr.mu.RLock()
	spec, ok := kr.kinds[kind]
	kr.mu.RUnlock()
	return spec, ok
}

// List returns all registered runtime kinds sorted deterministically.
func (kr *KindRegistry) List() []KindSpec {
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	out := make([]KindSpec, 0, len(kr.kinds))
	for _, s := range kr.kinds {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Builtin != out[j].Builtin {
			return out[i].Builtin
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// EffectiveKind returns Manifest.Kind, defaulting to "reims-vgpu" for legacy packages.
func (m Manifest) EffectiveKind() string {
	if strings.TrimSpace(m.Kind) != "" {
		return strings.TrimSpace(m.Kind)
	}
	return DefaultKind
}

// EffectiveRuntimeAPI returns Manifest.RuntimeAPI, defaulting to "1.0.0".
func (m Manifest) EffectiveRuntimeAPI() string {
	if strings.TrimSpace(m.RuntimeAPI) != "" {
		return strings.TrimSpace(m.RuntimeAPI)
	}
	return DefaultRuntimeAPI
}

// EffectiveCapabilities returns only capabilities declared by manifest.json.
// Runtime packages declare patch-derived capabilities at build time.
func (m Manifest) EffectiveCapabilities() []string {
	seen := make(map[string]bool, len(m.Capabilities))
	var out []string
	add := func(c string) {
		c = strings.TrimSpace(c)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, c := range m.Capabilities {
		add(c)
	}
	return out
}

// buggyWin32UnicodeInputPatchSHA256 is the SHA-256 of the initial
// reims-vgpu-win32-unicode-input.patch shipped in runtime-3731afd-p2/p3, which
// duplicated physical keystrokes (issue #14). Packages built with it must not
// get the "win32-unicode-input" capability.
const buggyWin32UnicodeInputPatchSHA256 = "0b34f7c0ebdf3ca537c7f4523af97967a06924aedba7058dbc978870f561b366"

// legacyCapabilities declares capabilities for built-in packages whose
// manifest.json predates the "capabilities" field. It runs once when the
// manifest is read, so callers only ever see declared capabilities. Other kinds
// must declare their own.
func legacyCapabilities(m Manifest) []string {
	if m.EffectiveKind() != DefaultKind {
		return nil
	}
	var out []string
	var hasWin32MappedRAM, hasIntelWHPXSuspend, hasVGPUSnapshotReplay bool
	for _, p := range m.Patches {
		low := strings.ToLower(p.Name)
		var c string
		switch {
		case strings.Contains(low, "nested-virt-nonfatal"):
			c = "nested-virt-nonfatal"
		case strings.Contains(low, "startup-ipis"):
			c = "win10-startup-ipis"
		case strings.Contains(low, "win10-compat"):
			c = "win10-compat"
		case strings.Contains(low, "coroutine-fiber"):
			c = "win32-coroutine-fiber"
		case strings.Contains(low, "win32-unicode-input"):
			if sha := strings.TrimSpace(p.SHA256); sha != "" && !strings.EqualFold(sha, buggyWin32UnicodeInputPatchSHA256) {
				c = "win32-unicode-input"
			}
		case strings.Contains(low, "display-fixed-mode"):
			c = "display-fixed-mode"
		case strings.Contains(low, "win32-mapped-ram-io"):
			hasWin32MappedRAM = true
		case strings.Contains(low, "intel-whpx-suspend"):
			hasIntelWHPXSuspend = true
		case strings.Contains(low, "reims-vgpu-snapshot-replay"):
			hasVGPUSnapshotReplay = true
		}
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if hasWin32MappedRAM && hasIntelWHPXSuspend && hasVGPUSnapshotReplay && !slices.Contains(out, "vm-suspend") {
		out = append(out, "vm-suspend")
	}
	return out
}

// HasCapability reports whether manifest.json declares capability capName.
func (m Manifest) HasCapability(capName string) bool {
	for _, c := range m.EffectiveCapabilities() {
		if strings.EqualFold(c, capName) {
			return true
		}
	}
	return false
}

// CheckCompatibility verifies that an installed runtime matches a driver's
// required runtime kind and runtime_api SemVer range (§5.2).
func CheckCompatibility(requiredKind, requiredAPIRange string, inst Installed) error {
	if requiredKind == "" {
		requiredKind = DefaultKind
	}
	gotKind := inst.Manifest.EffectiveKind()
	if inst.Kind != "" {
		gotKind = inst.Kind
	}
	if !strings.EqualFold(gotKind, requiredKind) {
		return fmt.Errorf("runtime kind mismatch: driver requires %q, installed runtime %s is %q", requiredKind, inst.Commit, gotKind)
	}
	if strings.TrimSpace(requiredAPIRange) != "" {
		gotAPI := inst.Manifest.EffectiveRuntimeAPI()
		if !pluginproto.MatchesRange(gotAPI, requiredAPIRange) {
			return fmt.Errorf("incompatible runtime_api: driver requires %s, runtime %s (%s) provides %s", requiredAPIRange, inst.Commit, gotKind, gotAPI)
		}
	}
	return nil
}

// ValidateThirdPartyProvenance enforces GPL/compliance provenance rules for
// third-party runtime packages (§5.2): must declare license and source archive,
// and cannot enter the official "stable" channel.
func ValidateThirdPartyProvenance(m Manifest) error {
	if strings.EqualFold(m.Channel, "stable") {
		return errors.New("third-party runtime packages cannot claim the official stable channel")
	}
	if strings.TrimSpace(m.License) == "" {
		return errors.New("third-party runtime manifest missing license declaration")
	}
	if strings.TrimSpace(m.SourcePackage) == "" {
		return errors.New("third-party runtime manifest missing source_package (required for GPL compliance)")
	}
	return nil
}

// ListByKind returns installed runtimes matching kind.
func ListByKind(cfg *config.Config, kind string) ([]Installed, error) {
	return listByKindWithRegistry(cfg, kind, nil)
}

func listByKindWithRegistry(cfg *config.Config, kind string, kr *KindRegistry) ([]Installed, error) {
	all, err := ListWithRegistry(cfg, kr)
	if err != nil {
		return nil, err
	}
	return installedForKind(all, kind), nil
}

func installedForKind(all []Installed, kind string) []Installed {
	if kind == "" {
		return all
	}
	var out []Installed
	for _, item := range all {
		k := item.Kind
		if k == "" {
			k = item.Manifest.EffectiveKind()
		}
		if strings.EqualFold(k, kind) {
			out = append(out, item)
		}
	}
	return out
}

// ResolveForKind returns the active runtime for kind, falling back to the
// newest installed runtime of that kind when only one exists (or for non-default kinds).
func ResolveForKind(cfg *config.Config, kind string) (*Installed, error) {
	return ResolveForKindWithRegistry(cfg, kind, nil)
}

// ResolveForKindWithRegistry resolves the active runtime for kind using kr's
// point-in-time KindSpec snapshot.
func ResolveForKindWithRegistry(cfg *config.Config, kind string, kr *KindRegistry) (*Installed, error) {
	return resolveForKind(cfg, kind, false, kr)
}

func resolveForKind(cfg *config.Config, kind string, strict bool, kr *KindRegistry) (*Installed, error) {
	state, _ := LoadMultiKindState(cfg)
	all, err := scanInstalled(cfg, kr, state, readManifest)
	if err != nil {
		return nil, err
	}
	return resolveInstalled(cfg, state, all, kind, strict)
}

func resolveInstalled(cfg *config.Config, state MultiKindState, all []Installed, kind string, strict bool) (*Installed, error) {
	if kind == "" {
		kind = DefaultKind
	}
	list := installedForKind(all, kind)
	selected := state.ActiveForKind(kind)
	if strings.EqualFold(kind, DefaultKind) {
		if selected == "" {
			selected = cfg.ActiveRuntime
		}
		target, err := releasedWire2().storedTarget(list, selected, strict)
		if err != nil || target != nil {
			return target, err
		}
	} else if selected != "" {
		for i := range list {
			if list[i].Commit == selected || strings.EqualFold(list[i].Kind+"/"+list[i].Commit, selected) {
				cp := list[i]
				return &cp, nil
			}
		}
	}
	if fallback := fallbackRuntime(list, kind, selected); fallback != nil {
		return fallback, nil
	}
	return nil, fmt.Errorf("%s: %w", kind, ErrNoActiveRuntime)
}

// A bundled entry is never an implicit default. For the built-in driver the
// old single-install fallback applies only to a physical runtime.
func fallbackRuntime(list []Installed, kind, selection string) *Installed {
	want := strings.TrimPrefix(selection, DefaultKind+"/")
	if strings.EqualFold(kind, DefaultKind) && (isBundledSelection(want) || want == stockWire2Commit[:7]) {
		return nil
	}
	var found *Installed
	for i := range list {
		r := &list[i]
		if !strings.EqualFold(r.Kind, kind) || r.BundledWith != "" {
			continue
		}
		if !strings.EqualFold(kind, DefaultKind) {
			return r
		}
		if found != nil {
			return nil
		}
		found = r
	}
	return found
}
