package plugin

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/syncutil"
	"github.com/Nwflower/reims-go/pkg/archive"
)

var (
	reReverseDomainID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)+$`)
	reKeyCombo        = regexp.MustCompile(`^[a-z0-9_]+(\+[a-z0-9_]+)*$`)
	reKeymapName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

var packageInstallLocks syncutil.KeyedMutex

// ForbiddenMarketPatterns enforces §1.3 & §9 market redlines: reject Apple
// proprietary payloads, closed firmware, and SMBIOS literal secrets.
var ForbiddenMarketPatterns = []string{
	".ipsw",
	"basesystem.dmg",
	"installesd.dmg",
	"apple-osk",
}

var reOSKAssignment = regexp.MustCompile(`(?i)\bosk\s*=\s*[^\s,"']{32,}`)

func containsForbiddenSMCKey(low string) bool {
	if strings.Contains(low, "isa-applesmc") && strings.Contains(low, "osk=") {
		return true
	}
	return reOSKAssignment.MatchString(low)
}

// SigningKey maps key IDs / publishers to ed25519 public keys and trust level.
type SigningKey struct {
	KeyID     string
	Publisher string
	Trust     TrustLevel
	PublicKey ed25519.PublicKey
}

// PackageInstallOptions controls optional expectations during transactional install.
type PackageInstallOptions struct {
	ExpectedID      string
	ExpectedVersion string
	HostVersion     string
	Keyring         []SigningKey
	AllowUnsigned   bool
	// IndexTrust is the trust a first-party market index vouches for. The
	// caller sets it only after the archive matched that index's SHA-256, so
	// it stands in for a signature. A valid signature still takes precedence
	// when it ranks higher, and a bad one still fails the install.
	IndexTrust TrustLevel
}

// InstalledPackage describes the verified result of a transactional package install.
type InstalledPackage struct {
	Manifest   Manifest   `json:"manifest"`
	InstallDir string     `json:"install_dir"`
	Trust      TrustLevel `json:"trust"`
	EntryPath  string     `json:"entry_path,omitempty"`
	EntryHash  string     `json:"entry_hash,omitempty"`
}

// DoctorFinding is one diagnostic item produced by `reims-go plugin doctor`.
type DoctorFinding struct {
	Severity string `json:"severity"` // "error" | "warn" | "ok"
	Check    string `json:"check"`
	Message  string `json:"message"`
}

// UIContract describes the exported frontend UI contract (`ui-contract.json`)
// used by `plugin doctor` to validate theme CSS selectors (§5.1).
type UIContract struct {
	UIAPI        string                 `json:"uiApi"`
	Tokens       []string               `json:"tokens"`
	Parts        []string               `json:"parts"`
	StateAttrs   []string               `json:"stateAttrs"`
	Slots        []string               `json:"slots"`
	Layers       []string               `json:"layers,omitempty"`
	Experimental UIContractExperimental `json:"experimental,omitempty"`
}

// UIContractExperimental lists published but not yet emitted contract entries
// (frontend/ui-contract.json "experimental").
type UIContractExperimental struct {
	Parts         []string `json:"parts,omitempty"`
	StateAttrs    []string `json:"stateAttrs,omitempty"`
	ItemStates    []string `json:"itemStates,omitempty"`
	Slots         []string `json:"slots,omitempty"`
	Layers        []string `json:"layers,omitempty"`
	LayoutOptions []string `json:"layoutOptions,omitempty"`
	Icons         []string `json:"icons,omitempty"`
	ViewLocations []string `json:"viewLocations,omitempty"`
	SDKEvents     []string `json:"sdkEvents,omitempty"`
}

// PluginsLayout returns the standard directories under `<DataRoot>/plugins/` (§6.1).
type PluginsLayout struct {
	Root string
}

func NewPluginsLayout(dataRoot string) PluginsLayout {
	return PluginsLayout{Root: filepath.Join(dataRoot, "plugins")}
}

func (l PluginsLayout) StatePath() string { return filepath.Join(l.Root, StateFileName) }
func (l PluginsLayout) PkgsDir() string   { return filepath.Join(l.Root, "pkgs") }
func (l PluginsLayout) PkgDir(id, ver string) string {
	return filepath.Join(l.Root, "pkgs", id, ver)
}
func (l PluginsLayout) DataDir(id string) string { return filepath.Join(l.Root, "data", id) }
func (l PluginsLayout) LogsDir() string          { return filepath.Join(l.Root, "logs") }
func (l PluginsLayout) LogPath(id string) string { return filepath.Join(l.Root, "logs", id+".log") }
func (l PluginsLayout) TmpDir() string           { return filepath.Join(l.Root, "tmp") }
func (l PluginsLayout) IndexCachePath() string   { return filepath.Join(l.Root, "index-cache.json") }

func currentPlatformTag() string {
	if override := strings.TrimSpace(os.Getenv("REIMS_GO_PLATFORM")); override != "" {
		return strings.ToLower(strings.ReplaceAll(override, "/", "-"))
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return runtime.GOOS + "-" + arch
}

// InstallArchive transactionally validates, verifies checksums/signatures, and
// atomically installs a plugin .zip archive into plugins/pkgs/<id>/<version>.
// Any failure removes the staging directory without altering existing state.
func InstallArchive(layout PluginsLayout, archivePath string, opts PackageInstallOptions) (*InstalledPackage, error) {
	if err := os.MkdirAll(layout.TmpDir(), 0o755); err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp(layout.TmpDir(), "stage-*")
	if err != nil {
		return nil, err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = removePackageDir(stageDir)
		}
	}()

	if err := extractPluginZip(archivePath, stageDir); err != nil {
		return nil, err
	}
	if err := checkMarketRedlines(stageDir); err != nil {
		return nil, err
	}

	manifestPath := filepath.Join(stageDir, "plugin.json")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("package missing plugin.json: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		return nil, fmt.Errorf("invalid plugin.json: %w", err)
	}
	if opts.ExpectedID != "" && m.ID != opts.ExpectedID {
		return nil, fmt.Errorf("package id mismatch (anti-swap): expected %q, got %q", opts.ExpectedID, m.ID)
	}
	if opts.ExpectedVersion != "" && m.Version != opts.ExpectedVersion {
		return nil, fmt.Errorf("package version mismatch (anti-swap): expected %q, got %q", opts.ExpectedVersion, m.Version)
	}
	if err := ValidateManifest(m, opts.HostVersion, false); err != nil {
		return nil, err
	}

	sumsPath := filepath.Join(stageDir, "SHA256SUMS")
	sumsRaw, err := os.ReadFile(sumsPath)
	if err != nil {
		return nil, fmt.Errorf("package missing SHA256SUMS: %w", err)
	}
	if err := verifyDirSHA256Sums(stageDir, sumsRaw); err != nil {
		return nil, err
	}

	trust := TrustCommunity
	sigPath := filepath.Join(stageDir, "SHA256SUMS.sig")
	if sigRaw, sigErr := os.ReadFile(sigPath); sigErr == nil {
		if len(opts.Keyring) > 0 {
			t, vErr := verifyEd25519Signature(sumsRaw, sigRaw, opts.Keyring)
			if vErr != nil {
				return nil, fmt.Errorf("invalid package signature: %w", vErr)
			}
			trust = t
		} else if !opts.AllowUnsigned {
			return nil, errors.New("package signature present but no trusted keyring configured")
		}
	} else if !errors.Is(sigErr, os.ErrNotExist) {
		return nil, sigErr
	} else if !opts.AllowUnsigned && len(opts.Keyring) > 0 {
		return nil, errors.New("unsigned plugin package rejected by policy")
	}
	if (opts.IndexTrust == TrustOfficial || opts.IndexTrust == TrustVerified) &&
		trustSortRank(opts.IndexTrust) > trustSortRank(trust) {
		trust = opts.IndexTrust
	}

	// Validate entry file(s) existence and compute entry hash for high-risk display and approval pinning.
	entryRel, _, entryHash, err := resolveManifestEntry(m, stageDir, true)
	if err != nil {
		return nil, err
	}

	if err := validateDiskContributions(m, stageDir); err != nil {
		return nil, err
	}

	// Enforce unified static security & packaging hard-gate before activation.
	scanRep := ScanDirectory(stageDir, opts.HostVersion, ScanOptions{
		Keyring:          opts.Keyring,
		RequireChecksums: true,
	})
	if scanRep.HardBlocked {
		reasons := make([]string, 0, len(scanRep.HardFindings))
		for _, f := range scanRep.HardFindings {
			if f.Target != "" {
				reasons = append(reasons, fmt.Sprintf("[%s] %s: %s", f.Check, f.Target, f.Message))
			} else {
				reasons = append(reasons, fmt.Sprintf("[%s] %s", f.Check, f.Message))
			}
		}
		return nil, fmt.Errorf("plugin package blocked by static security gate: %s", strings.Join(reasons, "; "))
	}

	// Atomically activate into pkgs/<id>/<version> after path-traversal validation.
	finalDir, err := safeJoin(layout.PkgsDir(), m.ID+"/"+m.Version)
	if err != nil {
		return nil, fmt.Errorf("invalid plugin install target: %w", err)
	}
	parentDir := filepath.Clean(filepath.Dir(finalDir))
	backupDir := ""
	activationErr := func() error {
		unlockInstall := packageInstallLocks.Lock(parentDir)
		defer unlockInstall()

		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return err
		}
		// If same version already exists, replace atomically via backup swap.
		if _, err := os.Stat(finalDir); err == nil {
			backupDir = finalDir + ".prev-" + fmt.Sprintf("%d", time.Now().UnixNano())
			if err := renamePackageDir(finalDir, backupDir); err != nil {
				return fmt.Errorf("prepare upgrade swap: %w", err)
			}
		}
		if err := renamePackageDir(stageDir, finalDir); err != nil {
			action := "activate plugin package"
			if isTransientRenameLockErr(err) {
				action += " (directory may be temporarily locked by antivirus or another process)"
			}
			if backupDir == "" {
				_ = os.Remove(parentDir)
			} else if rollbackErr := renamePackageDir(backupDir, finalDir); rollbackErr != nil {
				return fmt.Errorf("%s: %w; restore previous version from %s also failed: %w", action, err, backupDir, rollbackErr)
			}
			return fmt.Errorf("%s: %w", action, err)
		}
		cleanupStage = false
		return nil
	}()
	if activationErr != nil {
		return nil, activationErr
	}
	if backupDir != "" {
		_ = removePackageDir(backupDir)
	}

	entryAbs := ""
	if entryRel != "" {
		entryAbs = filepath.Join(finalDir, filepath.FromSlash(entryRel))
	}
	return &InstalledPackage{
		Manifest:   m,
		InstallDir: finalDir,
		Trust:      trust,
		EntryPath:  entryAbs,
		EntryHash:  entryHash,
	}, nil
}

// matchesCurrentPlatform reports whether platforms includes the current host
// platform (accepting both "windows-x64" and "windows/amd64" forms as well as
// "*" and "any", case-insensitively). An empty slice matches all platforms.
func matchesCurrentPlatform(platforms []string) bool {
	if len(platforms) == 0 {
		return true
	}
	curTag := currentPlatformTag()
	curPair := runtime.GOOS + "/" + runtime.GOARCH
	if override := strings.TrimSpace(os.Getenv("REIMS_GO_PLATFORM")); override != "" {
		curTag = strings.ToLower(override)
		curPair = strings.ToLower(strings.ReplaceAll(override, "-", "/"))
		if curPair == "windows/x64" {
			curPair = "windows/amd64"
		}
	}
	for _, p := range platforms {
		p = strings.TrimSpace(p)
		if p == "*" || strings.EqualFold(p, "any") || strings.EqualFold(p, curTag) || strings.EqualFold(p, curPair) {
			return true
		}
	}
	return false
}

// checkHostCompatibility is the shared platform and engines gate used by both
// market pre-download checks and manifest installation validation.
func checkHostCompatibility(platforms []string, engines Engines, hostVersion string) (bool, string) {
	if !matchesCurrentPlatform(platforms) {
		return false, fmt.Sprintf("platform %s not supported (requires %s)", currentPlatformTag(), strings.Join(platforms, ", "))
	}
	if reqAPI := strings.TrimSpace(engines.PluginAPI); reqAPI != "" && !MatchesRange(PluginAPIVersion, reqAPI) {
		return false, fmt.Sprintf("incompatible pluginApi: requires %s (host has %s)", reqAPI, PluginAPIVersion)
	}
	if reqUI := strings.TrimSpace(engines.UIAPI); reqUI != "" && !MatchesRange(UIAPIVersion, reqUI) {
		return false, fmt.Sprintf("incompatible uiApi: requires %s (host has %s)", reqUI, UIAPIVersion)
	}
	if reqBridge := strings.TrimSpace(engines.BridgeAPI); reqBridge != "" && !MatchesRange(BridgeAPIVersion, reqBridge) {
		return false, fmt.Sprintf("incompatible bridgeApi: requires %s (host has %s)", reqBridge, BridgeAPIVersion)
	}
	if reqHost := strings.TrimSpace(engines.ReimsGo); reqHost != "" && hostVersion != "" && hostVersion != "dev" && !MatchesRange(hostVersion, reqHost) {
		return false, fmt.Sprintf("incompatible reims-go: requires %s (host has %s)", reqHost, hostVersion)
	}
	return true, ""
}

// collectApprovalEntryPaths returns the primary executable/script entry path
// (preserving Sidecar first for L3 activation) and all deduplicated executable
// or UI script entry paths that must be covered by approval hash pinning.
func collectApprovalEntryPaths(m Manifest) (primary string, all []string) {
	seen := map[string]bool{}
	add := func(rel string) {
		rel = normalizeRel(rel)
		if rel == "" || seen[rel] {
			return
		}
		seen[rel] = true
		if primary == "" {
			primary = rel
		}
		all = append(all, rel)
	}
	add(m.Entry.Sidecar)
	add(m.Entry.Script)
	for _, p := range collectUIScriptPaths(m) {
		add(p)
	}
	return primary, all
}

// resolveManifestEntry resolves the primary entry file path and computes the
// approval SHA-256 digest covering all executable / UI script entries.
// For a single entry file, the digest is the raw file SHA-256 (matching L3
// sidecar hashes and sha256sum output). For multiple entries, it computes a
// deterministic composite SHA-256 over sorted "<rel>:<hex>\n" lines.
func resolveManifestEntry(m Manifest, rootDir string, requireFiles bool) (primaryRel, primaryAbs, entryHash string, err error) {
	primaryRel, allRels := collectApprovalEntryPaths(m)
	if len(allRels) == 0 {
		return "", "", "", nil
	}
	primaryAbs, err = safeJoin(rootDir, primaryRel)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid entry path %q: %w", primaryRel, err)
	}
	if len(allRels) == 1 {
		h, hErr := fileSHA256Hex(primaryAbs)
		if hErr != nil {
			if requireFiles {
				return "", "", "", fmt.Errorf("entry file %q missing: %w", primaryRel, hErr)
			}
			return primaryRel, primaryAbs, "", nil
		}
		return primaryRel, primaryAbs, h, nil
	}
	sorted := append([]string(nil), allRels...)
	sort.Strings(sorted)
	agg := sha256.New()
	for _, rel := range sorted {
		full, jErr := safeJoin(rootDir, rel)
		if jErr != nil {
			return "", "", "", fmt.Errorf("invalid entry path %q: %w", rel, jErr)
		}
		h, hErr := fileSHA256Hex(full)
		if hErr != nil {
			if requireFiles {
				return "", "", "", fmt.Errorf("entry file %q missing: %w", rel, hErr)
			}
			return primaryRel, primaryAbs, "", nil
		}
		_, _ = fmt.Fprintf(agg, "%s:%s\n", rel, h)
	}
	return primaryRel, primaryAbs, hex.EncodeToString(agg.Sum(nil)), nil
}

const maxPluginArchiveBytes = int64(512 << 20)

func extractPluginZip(archivePath, destDir string) error {
	return archive.ExtractZip(archivePath, destDir, archive.Options{
		MaxFiles:         2048,
		MaxFileBytes:     256 << 20,
		MaxTotalBytes:    maxPluginArchiveBytes,
		PreserveExecBits: true,
	})
}

func checkMarketRedlines(root string) error {
	return filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		lowName := strings.ToLower(info.Name())
		for _, pat := range ForbiddenMarketPatterns {
			if strings.Contains(lowName, pat) {
				return fmt.Errorf("forbidden proprietary file detected (%s)", info.Name())
			}
		}
		// Quick scan of small text/json manifests for Apple OSK patterns.
		if info.Size() <= 256*1024 && (strings.HasSuffix(lowName, ".json") || strings.HasSuffix(lowName, ".toml") || strings.HasSuffix(lowName, ".txt")) {
			if b, rErr := os.ReadFile(p); rErr == nil {
				low := strings.ToLower(string(b))
				if containsForbiddenSMCKey(low) {
					return fmt.Errorf("forbidden Apple SMC OSK detected in %s", info.Name())
				}
			}
		}
		return nil
	})
}

func verifyDirSHA256Sums(root string, sumsRaw []byte) error {
	expected := make(map[string]string)
	for _, rawLine := range strings.Split(string(sumsRaw), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if len(trimmed) < 66 {
			return fmt.Errorf("malformed SHA256SUMS line: %q", strings.TrimSpace(line))
		}
		hashHex := strings.ToLower(trimmed[:64])
		if _, err := hex.DecodeString(hashHex); err != nil {
			return fmt.Errorf("malformed SHA256SUMS line: %q", strings.TrimSpace(line))
		}
		rest := trimmed[64:]
		switch {
		case strings.HasPrefix(rest, "  "), strings.HasPrefix(rest, " *"):
			rest = rest[2:]
		case strings.HasPrefix(rest, " "), strings.HasPrefix(rest, "\t"):
			rest = rest[1:]
		default:
			return fmt.Errorf("malformed SHA256SUMS line: %q", strings.TrimSpace(line))
		}
		if rest == "" || strings.ContainsRune(rest, '\\') {
			return fmt.Errorf("malformed SHA256SUMS line: %q", strings.TrimSpace(line))
		}
		rel := strings.TrimPrefix(rest, "./")
		if _, dup := expected[rel]; dup {
			return fmt.Errorf("duplicate SHA256SUMS entry: %s", rel)
		}
		expected[rel] = hashHex
	}
	if len(expected) == 0 {
		return errors.New("SHA256SUMS is empty")
	}
	// Check every declared file matches its hash.
	for rel, wantHash := range expected {
		full, err := safeJoin(root, rel)
		if err != nil {
			return err
		}
		got, err := fileSHA256Hex(full)
		if err != nil {
			return fmt.Errorf("SHA256SUMS file missing %s: %w", rel, err)
		}
		if got != wantHash {
			return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s", rel, wantHash, got)
		}
	}
	// Ensure no unhashed extra files exist (except SHA256SUMS and SHA256SUMS.sig).
	return filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "SHA256SUMS" || rel == "SHA256SUMS.sig" {
			return nil
		}
		if _, ok := expected[rel]; !ok {
			return fmt.Errorf("unverified file in package not listed in SHA256SUMS: %s", rel)
		}
		return nil
	})
}

func verifyEd25519Signature(message, sigRaw []byte, keyring []SigningKey) (TrustLevel, error) {
	sigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigRaw)))
	if err != nil {
		// Also accept raw 64-byte binary signature.
		if len(sigRaw) == ed25519.SignatureSize {
			sigBytes = sigRaw
		} else {
			return TrustCommunity, fmt.Errorf("decode signature: %w", err)
		}
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return TrustCommunity, fmt.Errorf("unexpected ed25519 signature size %d", len(sigBytes))
	}
	for _, k := range keyring {
		if len(k.PublicKey) == ed25519.PublicKeySize && ed25519.Verify(k.PublicKey, message, sigBytes) {
			return k.Trust, nil
		}
	}
	return TrustCommunity, errors.New("signature did not match any trusted signing key")
}

func validateDiskContributions(m Manifest, rootDir string) error {
	for _, entry := range ManifestL4Entries(m) {
		if err := m.checkL4File(rootDir, entry.Entry); err != nil {
			return fmt.Errorf("invalid %s entry %q: %w", entry.Kind, entry.Entry, err)
		}
	}
	for _, th := range m.Contributes.Themes {
		if err := ValidateThemeContribution(th, rootDir); err != nil {
			return err
		}
	}
	if strings.TrimSpace(m.L10n) != "" {
		if err := validatePluginL10nDir(m.L10n, rootDir); err != nil {
			return err
		}
	}
	for _, lc := range m.Contributes.Locales {
		if err := ValidateLocaleContribution(lc, rootDir); err != nil {
			return err
		}
	}
	return nil
}

func fileSHA256Hex(p string) (string, error) {
	return fetch.FileSHA256(p)
}
