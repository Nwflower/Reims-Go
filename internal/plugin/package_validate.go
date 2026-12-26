package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
)

// ValidateManifest validates plugin.json schema, ID, SemVer, engines, platforms,
// permissions, and runtime provenance (§6.2, §7.1, §9).
func ValidateManifest(m Manifest, hostVersion string, isBuiltinOrBundled bool) error {
	if m.Schema != 0 && m.Schema != ManifestSchemaVersion {
		return fmt.Errorf("unsupported plugin manifest schema %d (expected %d)", m.Schema, ManifestSchemaVersion)
	}
	if !reReverseDomainID.MatchString(m.ID) {
		return fmt.Errorf("invalid plugin id %q (must be reverse-domain lowercase, e.g. vendor.feature)", m.ID)
	}
	if !isBuiltinOrBundled && strings.HasPrefix(m.ID, "builtin.") {
		return fmt.Errorf("plugin id %q uses reserved builtin. namespace", m.ID)
	}
	if m.Version == "" || strings.TrimSpace(m.Version) != m.Version {
		return fmt.Errorf("invalid plugin version %q: must not contain surrounding whitespace", m.Version)
	}
	if _, err := ParseSemVer(m.Version); err != nil {
		return fmt.Errorf("invalid plugin version %q: %w", m.Version, err)
	}
	if !m.Name.HasAny() {
		return errors.New("plugin manifest missing localized name")
	}
	if m.DefaultEnabled && !isBuiltinOrBundled {
		return errors.New("only builtin or bundled plugins may set defaultEnabled=true")
	}
	if bad := ForbiddenPermissions(m.Permissions); len(bad) > 0 {
		return fmt.Errorf("plugin requests forbidden or unknown permissions: %s", strings.Join(bad, ", "))
	}
	platforms := m.Platforms
	if LinuxDeclarativeRelax(m.InferTier(isBuiltinOrBundled), m.Permissions) {
		platforms = LinuxRelaxedPlatforms(platforms)
	}
	if compat, reason := checkHostCompatibility(platforms, m.Engines, hostVersion); !compat {
		return errors.New(reason)
	}
	if len(m.Contributes.Runtimes) > 0 {
		if m.Provenance == nil || strings.TrimSpace(m.Provenance.SourcePackage) == "" || strings.TrimSpace(m.License) == "" {
			return errors.New("runtime plugin packages must declare license and provenance.sourcePackage")
		}
	}
	if !isBuiltinOrBundled {
		permSet := make(map[string]bool, len(m.Permissions))
		for _, p := range m.Permissions {
			permSet[p] = true
		}
		hasThemeUIScript := false
		for _, th := range m.Contributes.Themes {
			if strings.TrimSpace(th.UIScript) != "" {
				hasThemeUIScript = true
				break
			}
		}
		if (strings.TrimSpace(m.Entry.UIScript) != "" || len(m.Contributes.UIScripts) > 0 || hasThemeUIScript) && !permSet["ui:script"] {
			return errors.New("plugin declaring uiScript must request permission \"ui:script\"")
		}
		if len(m.Contributes.RuleHooks) > 0 && !permSet["vm:intent"] {
			return errors.New("plugin declaring ruleHooks must request permission \"vm:intent\"")
		}
		if len(m.Contributes.GuestDrivers) > 0 && !permSet["driver:vm"] {
			return errors.New("plugin declaring guestDrivers must request permission \"driver:vm\"")
		}
		if len(m.Contributes.InputFilters) > 0 && !permSet["input:filter"] {
			return errors.New("plugin declaring inputFilters must request permission \"input:filter\"")
		}
		if len(m.Contributes.Runtimes) > 0 && !permSet["runtime:provider"] {
			return errors.New("plugin declaring runtimes must request permission \"runtime:provider\"")
		}
		if len(m.Contributes.ImageSources) > 0 {
			if !permSet["ui:slot"] {
				return errors.New("plugin declaring imageSources must request permission \"ui:slot\"")
			}
			for _, src := range m.Contributes.ImageSources {
				if strings.TrimSpace(src.Native) != "" {
					return fmt.Errorf("external image source %q may not declare native renderer", src.ID)
				}
			}
		}
	}
	for _, d := range m.Contributes.GuestDrivers {
		switch d.ConsoleEndpoint {
		case "", "qmp", "driver":
		default:
			return fmt.Errorf("guest driver %q has invalid consoleEndpoint %q (use \"qmp\" or \"driver\")", d.ID, d.ConsoleEndpoint)
		}
		if combo := strings.TrimSpace(d.PasteCombo); combo != "" && !reKeyCombo.MatchString(combo) {
			return fmt.Errorf("guest driver %q has invalid pasteCombo %q (use modifier+key names such as \"ctrl+v\")", d.ID, d.PasteCombo)
		}
		if km := strings.TrimSpace(d.Keymap); km != "" && !reKeymapName.MatchString(km) {
			return fmt.Errorf("guest driver %q has invalid keymap %q", d.ID, d.Keymap)
		}
		for _, root := range d.VMRoots {
			root = strings.TrimSpace(root)
			clean := path.Clean(root)
			if root == "" || strings.Contains(root, `\`) || path.IsAbs(root) || filepath.IsAbs(root) || filepath.VolumeName(root) != "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
				return fmt.Errorf("guest driver %q has invalid VM root %q: must be a relative path inside DataRoot", d.ID, root)
			}
		}
	}
	if dir := strings.TrimSpace(m.Entry.PanelDir); dir != "" {
		if err := validateSafeManifestAsset(dir, ""); err != nil {
			return fmt.Errorf("invalid entry.panelDir %q: %w", dir, err)
		}
	}
	for _, panel := range m.Contributes.Panels {
		entry := strings.TrimSpace(panel.Entry)
		if entry == "" {
			entry = "index.html"
		}
		if err := validateSafeManifestAsset(entry, ""); err != nil {
			return fmt.Errorf("invalid panel %q entry %q: %w", panel.ID, panel.Entry, err)
		}
	}
	for _, th := range m.Contributes.Themes {
		if err := ValidateThemeContribution(th, ""); err != nil {
			return err
		}
	}
	if err := ValidatePluginIcon(m.Icon, isBuiltinOrBundled); err != nil {
		return err
	}
	if err := validateUIContract(m); err != nil {
		return err
	}
	if strings.TrimSpace(m.L10n) != "" {
		if err := validatePluginL10nDir(m.L10n, ""); err != nil {
			return err
		}
	}
	for _, lc := range m.Contributes.Locales {
		if err := ValidateLocaleContribution(lc, ""); err != nil {
			return err
		}
	}
	return nil
}

const (
	maxLocaleFileBytes      = 2 << 20 // 2 MiB per JSON catalog
	maxLocaleTotalFontBytes = 8 << 20 // 8 MiB cumulative WOFF2 fonts per locale contribution
)

var allowedLocaleDomainKeys = map[string]bool{
	"core":           true,
	"vm":             true,
	"wizard":         true,
	"settings":       true,
	"plugins":        true,
	"native":         true,
	"macosGlossary":  true,
	"macos-glossary": true,
}

func validatePluginL10nDir(relDir, rootDir string) error {
	clean := strings.Trim(strings.TrimSpace(relDir), "/")
	if clean == "" {
		return errors.New("l10n directory cannot be empty")
	}
	if strings.ContainsAny(clean, "\"'\\;{}()\r\n\x00") || !reSafeAssetRel.MatchString(clean) || reSchemePrefix.MatchString(clean) {
		return fmt.Errorf("invalid l10n directory %q", relDir)
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid l10n directory segment in %q", relDir)
		}
	}
	if rootDir != "" {
		full, err := safeJoin(rootDir, clean)
		if err != nil {
			return fmt.Errorf("invalid l10n directory %q: %w", relDir, err)
		}
		entries, err := os.ReadDir(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("read l10n directory %q: %w", relDir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
				continue
			}
			msgs, err := loadLocaleJSONFile(rootDir, clean+"/"+ent.Name())
			if err != nil {
				return fmt.Errorf("l10n file %s/%s: %w", clean, ent.Name(), err)
			}
			if err := validateICUMap(msgs, clean+"/"+ent.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateICUMap(msgs map[string]string, ctxLabel string) error {
	for k, v := range msgs {
		if _, _, err := i18n.ParseICU(v); err != nil {
			return fmt.Errorf("%s key %q has invalid ICU template: %w", ctxLabel, k, err)
		}
	}
	return nil
}

// ValidateLocaleContribution checks a declarative locale pack contribution.
// When rootDir is non-empty, referenced JSON files and WOFF2 fonts are also read and verified.
func ValidateLocaleContribution(lc LocaleContribution, rootDir string) error {
	if _, ok := i18n.ParseLocale(lc.Locale); !ok {
		return fmt.Errorf("invalid locale tag %q", lc.Locale)
	}
	if strings.TrimSpace(lc.Fallback) != "" {
		if _, ok := i18n.ParseLocale(lc.Fallback); !ok {
			return fmt.Errorf("locale %q has invalid fallback tag %q", lc.Locale, lc.Fallback)
		}
	}
	hasFile := strings.TrimSpace(lc.File) != ""
	hasBackendFile := strings.TrimSpace(lc.BackendFile) != ""
	if !hasFile && !hasBackendFile && len(lc.Files) == 0 && len(lc.Messages) == 0 && len(lc.Backend) == 0 && len(lc.PluginOverrides) == 0 && len(lc.Fonts) == 0 {
		return fmt.Errorf("locale %q must declare files, file, backendFile, messages, backend, fonts, or pluginOverrides", lc.Locale)
	}
	checkFile := func(rel, field string) error {
		if strings.TrimSpace(rel) == "" {
			return nil
		}
		if err := validateSafeManifestAsset(rel, rootDir); err != nil {
			return fmt.Errorf("locale %q invalid %s %q: %w", lc.Locale, field, rel, err)
		}
		if !strings.EqualFold(path.Ext(strings.TrimSpace(rel)), ".json") {
			return fmt.Errorf("locale %q %s %q must be a .json file", lc.Locale, field, rel)
		}
		if rootDir != "" {
			msgs, err := loadLocaleJSONFile(rootDir, rel)
			if err != nil {
				return fmt.Errorf("locale %q invalid %s %q: %w", lc.Locale, field, rel, err)
			}
			if err := validateICUMap(msgs, fmt.Sprintf("locale %q %s (%s)", lc.Locale, field, rel)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkFile(lc.File, "file"); err != nil {
		return err
	}
	if err := checkFile(lc.BackendFile, "backendFile"); err != nil {
		return err
	}
	for dom, rel := range lc.Files {
		if !allowedLocaleDomainKeys[dom] {
			return fmt.Errorf("locale %q unknown domain key %q in files", lc.Locale, dom)
		}
		if err := checkFile(rel, "files."+dom); err != nil {
			return err
		}
	}
	if err := validateICUMap(lc.Messages, fmt.Sprintf("locale %q messages", lc.Locale)); err != nil {
		return err
	}
	if err := validateICUMap(lc.Backend, fmt.Sprintf("locale %q backend", lc.Locale)); err != nil {
		return err
	}

	var totalFontBytes int64
	for _, f := range lc.Fonts {
		if !reSafeFontFamily.MatchString(strings.TrimSpace(f.Family)) || strings.Contains(strings.ToLower(f.Family), "</style") {
			return fmt.Errorf("locale %q invalid font family %q", lc.Locale, f.Family)
		}
		if !strings.EqualFold(path.Ext(strings.TrimSpace(f.File)), ".woff2") {
			return fmt.Errorf("locale %q font %q must be a .woff2 file", lc.Locale, f.File)
		}
		if err := validateSafeManifestAsset(f.File, rootDir); err != nil {
			return fmt.Errorf("locale %q font file %q: %w", lc.Locale, f.File, err)
		}
		if f.Weight != "" && !reFontWeight.MatchString(f.Weight) {
			return fmt.Errorf("locale %q invalid font weight %q", lc.Locale, f.Weight)
		}
		if f.Style != "" && !reFontStyle.MatchString(strings.TrimSpace(f.Style)) {
			return fmt.Errorf("locale %q invalid font style %q", lc.Locale, f.Style)
		}
		if f.UnicodeRange != "" && !reUnicodeRange.MatchString(f.UnicodeRange) {
			return fmt.Errorf("locale %q invalid font unicodeRange %q", lc.Locale, f.UnicodeRange)
		}
		if rootDir != "" {
			full, err := safeJoin(rootDir, f.File)
			if err != nil {
				return err
			}
			st, err := os.Stat(full)
			if err != nil {
				return fmt.Errorf("locale %q font %q: %w", lc.Locale, f.File, err)
			}
			totalFontBytes += st.Size()
			if totalFontBytes > maxLocaleTotalFontBytes {
				return fmt.Errorf("locale %q bundled fonts exceed %d MiB limit", lc.Locale, maxLocaleTotalFontBytes>>20)
			}
			if err := verifyWOFF2Header(full); err != nil {
				return fmt.Errorf("locale %q font %q: %w", lc.Locale, f.File, err)
			}
		}
	}

	for targetID, ov := range lc.PluginOverrides {
		if !reReverseDomainID.MatchString(targetID) {
			return fmt.Errorf("locale %q pluginOverrides has invalid target plugin id %q", lc.Locale, targetID)
		}
		if err := checkFile(ov.MessagesFile, "pluginOverrides."+targetID+".messagesFile"); err != nil {
			return err
		}
		if err := validateICUMap(ov.Messages, fmt.Sprintf("locale %q pluginOverrides.%s.messages", lc.Locale, targetID)); err != nil {
			return err
		}
		if strings.TrimSpace(ov.ManifestFile) != "" {
			if err := validateSafeManifestAsset(ov.ManifestFile, rootDir); err != nil {
				return fmt.Errorf("locale %q pluginOverrides.%s.manifestFile: %w", lc.Locale, targetID, err)
			}
			if !strings.EqualFold(path.Ext(strings.TrimSpace(ov.ManifestFile)), ".json") {
				return fmt.Errorf("locale %q pluginOverrides.%s.manifestFile %q must be a .json file", lc.Locale, targetID, ov.ManifestFile)
			}
			if rootDir != "" {
				if _, err := loadPluginManifestOverrideFile(rootDir, ov.ManifestFile); err != nil {
					return fmt.Errorf("locale %q pluginOverrides.%s.manifestFile %q: %w", lc.Locale, targetID, ov.ManifestFile, err)
				}
			}
		}
	}
	return nil
}

func verifyWOFF2Header(fullPath string) error {
	fh, err := os.Open(fullPath)
	if err != nil {
		return err
	}
	defer fh.Close()
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil {
		return errors.New("file too short to be a valid WOFF2 font")
	}
	if string(magic[:]) != "wOF2" {
		return errors.New("invalid WOFF2 magic header (expected wOF2)")
	}
	return nil
}

func loadPluginManifestOverrideFile(rootDir, rel string) (*PluginManifestOverride, error) {
	full, err := safeJoin(rootDir, rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if st.IsDir() || st.Size() > maxLocaleFileBytes {
		return nil, errors.New("invalid manifest override file")
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	var out PluginManifestOverride
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func loadLocaleJSONFile(rootDir, rel string) (map[string]string, error) {
	full, err := safeJoin(rootDir, rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, errors.New("path is a directory")
	}
	if st.Size() > maxLocaleFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxLocaleFileBytes)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	return parseLocaleMessagesJSON(raw)
}

func parseLocaleMessagesJSON(raw []byte) (map[string]string, error) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("must be a JSON object: %w", err)
	}
	out := make(map[string]string, len(entries))
	for k, v := range entries {
		if strings.HasPrefix(k, "$") {
			continue
		}
		var plain string
		if err := json.Unmarshal(v, &plain); err == nil {
			out[k] = plain
			continue
		}
		var structured struct {
			Message *string `json:"message"`
		}
		if err := json.Unmarshal(v, &structured); err == nil && structured.Message != nil {
			out[k] = *structured.Message
			continue
		}
		return nil, fmt.Errorf("key %q must be a string or an object with a string \"message\" field", k)
	}
	return out, nil
}

var (
	reCSSClass = regexp.MustCompile(`\.([a-zA-Z_-][a-zA-Z0-9_-]*)`)
	reCSSVar   = regexp.MustCompile(`var\(\s*(--[a-zA-Z0-9_-]+)`)
)

// stripCSSNonCode replaces CSS comments, quoted strings, and url(...) arguments
// with spaces so contract selector/variable regexes never match inside comments
// or asset filenames (such as /* studio.js */ or url(assets/bg.png)).
func stripCSSNonCode(css string) string {
	var b strings.Builder
	b.Grow(len(css))
	n := len(css)
	i := 0

	skipComment := func() bool {
		if i+1 >= n || css[i] != '/' || css[i+1] != '*' {
			return false
		}
		end := strings.Index(css[i+2:], "*/")
		if end < 0 {
			i = n
			return true
		}
		i += 2 + end + 2
		return true
	}

	skipQuoted := func() bool {
		if i >= n || (css[i] != '"' && css[i] != '\'') {
			return false
		}
		q := css[i]
		i++
		for i < n {
			if css[i] == '\\' && i+1 < n {
				if css[i+1] == '\r' && i+2 < n && css[i+2] == '\n' {
					i += 3
					continue
				}
				i += 2
				continue
			}
			if css[i] == q || css[i] == '\n' || css[i] == '\r' {
				i++
				break
			}
			i++
		}
		return true
	}

	for i < n {
		if skipComment() || skipQuoted() {
			b.WriteByte(' ')
			continue
		}
		// url(...) function (case-insensitive, not part of a longer identifier)
		if i+4 <= n && strings.EqualFold(css[i:i+4], "url(") && (i == 0 || !isCSSIdentChar(css[i-1])) {
			b.WriteString("url()")
			i += 4
			for i < n {
				if skipComment() || skipQuoted() {
					continue
				}
				if css[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if css[i] == ')' {
					i++
					break
				}
				i++
			}
			continue
		}
		b.WriteByte(css[i])
		i++
	}
	return b.String()
}

// CheckCSSAgainstContract verifies that a theme stylesheet only references
// contract part classes (`rg-p-*`) and contract design tokens (§5.1).
func CheckCSSAgainstContract(css string, contract UIContract) []string {
	cleaned := stripCSSNonCode(css)
	partSet := make(map[string]bool, len(contract.Parts))
	for _, p := range contract.Parts {
		partSet[p] = true
	}
	experimentalParts := make(map[string]bool, len(contract.Experimental.Parts))
	for _, p := range contract.Experimental.Parts {
		experimentalParts[p] = true
	}
	tokenSet := make(map[string]bool, len(contract.Tokens))
	for _, tk := range contract.Tokens {
		tokenSet[tk] = true
	}
	var issues []string
	seen := map[string]bool{}
	for _, m := range reCSSClass.FindAllStringSubmatch(cleaned, -1) {
		cls := m[1]
		if !partSet[cls] && !seen["cls:"+cls] {
			seen["cls:"+cls] = true
			if experimentalParts[cls] {
				issues = append(issues, fmt.Sprintf("selector class .%s is an experimental ui-contract part the host does not emit yet", cls))
			} else {
				issues = append(issues, fmt.Sprintf("selector class .%s is not in ui-contract parts", cls))
			}
		}
	}
	for _, m := range reCSSVar.FindAllStringSubmatch(cleaned, -1) {
		v := m[1]
		if !tokenSet[v] && !strings.HasPrefix(v, "--theme-") && !seen["var:"+v] {
			seen["var:"+v] = true
			issues = append(issues, fmt.Sprintf("CSS variable %s is not in ui-contract tokens", v))
		}
	}
	sort.Strings(issues)
	return issues
}
