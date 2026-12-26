package i18n

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

type Locale string

const (
	Auto Locale = "auto"
	ZhCN Locale = "zh-CN"
	EnUS Locale = "en-US"
	EnXA Locale = "en-XA" // Developer/QA pseudo-locale (accented + expanded + ⟦...⟧)
)

// PluginCatalog holds backend/CLI/native message overrides contributed by
// enabled locale plugins for a single canonical locale tag.
type PluginCatalog struct {
	Fallback Locale
	Messages map[string]string
}

var (
	pluginCatalogMu sync.RWMutex
	pluginCatalogs  map[Locale]PluginCatalog
)

// SetPluginCatalogs replaces the active backend/CLI plugin translation overlay.
func SetPluginCatalogs(packs map[Locale]PluginCatalog) {
	copied := make(map[Locale]PluginCatalog, len(packs))
	for loc, p := range packs {
		canon, ok := ParseLocale(string(loc))
		if !ok || canon == Auto {
			continue
		}
		msgs := make(map[string]string, len(p.Messages))
		for k, v := range p.Messages {
			if k != "" && v != "" {
				msgs[k] = rewriteLegacyPositionalVerbs(v)
			}
		}
		fb := p.Fallback
		if fb != "" {
			if cfb, ok := ParseLocale(string(fb)); ok && cfb != Auto {
				fb = cfb
			} else {
				fb = ""
			}
		}
		copied[canon] = PluginCatalog{Fallback: fb, Messages: msgs}
	}
	pluginCatalogMu.Lock()
	pluginCatalogs = copied
	pluginCatalogMu.Unlock()
}

// rewriteLegacyPositionalVerbs safely converts v1 widthless printf verbs (%s/%d/%v)
// in legacy plugin catalogs into bounded ICU positional placeholders ({0}, {1}, ...)
// without ever invoking fmt.Sprintf (preventing %999999999s memory-amplification DoS
// and literal '%' corruption).
func rewriteLegacyPositionalVerbs(s string) string {
	if strings.IndexByte(s, '%') < 0 || strings.IndexByte(s, '{') >= 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	argIdx := 0
	replaced := false
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+1 < len(s) {
			switch s[i+1] {
			case '%':
				b.WriteByte('%')
				i++
				replaced = true
				continue
			case 's', 'd', 'v':
				b.WriteByte('{')
				b.WriteString(strconv.Itoa(argIdx))
				b.WriteByte('}')
				argIdx++
				i++
				replaced = true
				continue
			}
		}
		b.WriteByte(s[i])
	}
	if !replaced {
		return s
	}
	return b.String()
}

func primarySubtag(tag string) string {
	s := strings.ToLower(strings.TrimSpace(tag))
	if idx := strings.IndexAny(s, "-_"); idx >= 0 {
		return s[:idx]
	}
	return s
}

// IsRTLLocale reports whether loc uses a right-to-left script direction.
func IsRTLLocale(loc Locale) bool {
	switch primarySubtag(string(ResolveLocale(string(loc)))) {
	case "ar", "he", "iw", "fa", "ur", "ps", "dv", "yi":
		return true
	default:
		return false
	}
}

// ParseLocale validates and canonicalizes a BCP-47 locale tag (e.g.
// "zh_CN.UTF-8" -> "zh-CN", "ja_jp" -> "ja-JP", "zh-hant" -> "zh-Hant").
// Note: "auto" is a preference sentinel rather than a concrete locale tag; use
// ParsePreference when reading config preferences.
func ParseLocale(raw string) (Locale, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "_", "-")
	if strings.EqualFold(s, "auto") {
		return "", false
	}
	if len(s) < 2 || len(s) > 35 {
		return "", false
	}
	parts := strings.Split(s, "-")
	if len(parts) == 0 || len(parts) > 4 {
		return "", false
	}
	for i, part := range parts {
		if part == "" || len(part) > 8 {
			return "", false
		}
		for j := 0; j < len(part); j++ {
			c := part[j]
			isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
			isDigit := c >= '0' && c <= '9'
			if i == 0 && !isLetter {
				return "", false
			}
			if !isLetter && !isDigit {
				return "", false
			}
		}
	}
	if len(parts[0]) < 2 || len(parts[0]) > 3 {
		return "", false
	}
	lower := strings.ToLower(strings.Join(parts, "-"))
	switch lower {
	case "zh", "zh-cn", "zh-hans", "zh-hans-cn":
		return ZhCN, true
	case "en", "en-us":
		return EnUS, true
	case "en-xa", "qps-ploc":
		return EnXA, true
	}
	out := make([]string, len(parts))
	out[0] = strings.ToLower(parts[0])
	for i := 1; i < len(parts); i++ {
		p := parts[i]
		switch {
		case len(p) == 4 && isAllLetters(p):
			out[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
		case len(p) == 2 && isAllLetters(p):
			out[i] = strings.ToUpper(p)
		default:
			out[i] = strings.ToLower(p)
		}
	}
	return Locale(strings.Join(out, "-")), true
}

func isAllLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return len(s) > 0
}

// ParsePreference parses a persisted or user-selected language preference,
// preserving "auto" ("follow OS display language") as well as concrete BCP-47 tags.
func ParsePreference(raw string) Locale {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, string(Auto)) {
		return Auto
	}
	if loc, ok := ParseLocale(s); ok {
		return loc
	}
	return Normalize(s)
}

// ResolveLocale resolves any preference or tag into a concrete active Locale.
// When raw is "" or "auto", it dynamically resolves against the OS locale and
// currently active plugin language packs.
func ResolveLocale(raw string) Locale {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, string(Auto)) {
		return EffectiveLocale(Auto)
	}
	if loc, ok := ParseLocale(s); ok {
		return loc
	}
	return Normalize(s)
}

// DefaultFallback returns the built-in fallback locale for any locale tag.
func DefaultFallback(loc Locale) Locale {
	if primarySubtag(string(loc)) == "zh" {
		return ZhCN
	}
	return EnUS
}

// DirOf returns the HTML/CSS writing direction ("rtl" or "ltr") for loc.
func DirOf(loc Locale) string {
	if IsRTLLocale(loc) {
		return "rtl"
	}
	return "ltr"
}

// Normalize maps user or OS locale strings directly onto the two built-in locales.
func Normalize(raw string) Locale {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(s, "zh"):
		return ZhCN
	case strings.HasPrefix(s, "en-xa"), strings.HasPrefix(s, "qps-ploc"):
		return EnXA
	case strings.HasPrefix(s, "en"):
		return EnUS
	default:
		return ZhCN
	}
}

var osLocaleFn = detectOSLocale

// DetectOSLocaleTag returns the canonicalized uncollapsed OS or environment
// BCP-47 tag (e.g. "ja-JP", "zh-TW", "zh-HK", "en-US", "zh-CN") without
// collapsing non-built-in languages into binary zh-CN/en-US.
func DetectOSLocaleTag() Locale {
	for _, k := range []string{"REIMS_GO_LANG", "LC_ALL", "LANG"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			base := v
			if dot := strings.IndexAny(base, ".@"); dot > 0 {
				base = base[:dot]
			}
			if strings.EqualFold(base, "C") || strings.EqualFold(base, "POSIX") {
				return EnUS
			}
			if loc, ok := ParseLocale(v); ok {
				return loc
			}
			return Normalize(v)
		}
	}
	if osLoc := strings.TrimSpace(osLocaleFn()); osLoc != "" {
		if loc, ok := ParseLocale(osLoc); ok {
			return loc
		}
		if strings.HasPrefix(strings.ToLower(osLoc), "zh") {
			return ZhCN
		}
		return EnUS
	}
	return ZhCN
}

// EffectiveLocale computes the concrete runtime Locale for a preference:
//   - If pref is "auto" or empty, matches DetectOSLocaleTag() against active
//     plugin catalogs via FallbackChain (e.g. OS "zh-HK" matches an installed
//     "zh-TW" pack; OS "ja-JP" matches an installed "ja-JP" pack; otherwise
//     gracefully falls back to built-in zh-CN or en-US).
//   - If pref is a concrete non-built-in tag (e.g. "ja-JP"), verifies that an
//     active language pack covers it (or a fallback hop); if the pack was
//     disabled/uninstalled or safe mode is active, falls back cleanly.
func EffectiveLocale(pref Locale) Locale {
	var target Locale
	s := strings.TrimSpace(string(pref))
	if s != "" && !strings.EqualFold(s, string(Auto)) {
		if loc, ok := ParseLocale(s); ok {
			target = loc
		} else {
			return Normalize(s)
		}
	} else {
		target = DetectOSLocaleTag()
	}

	if target == ZhCN || target == EnUS || target == EnXA {
		return target
	}
	chain := FallbackChain(target)
	pluginCatalogMu.RLock()
	for _, cand := range chain {
		if cand == ZhCN || cand == EnUS || cand == EnXA {
			pluginCatalogMu.RUnlock()
			return cand
		}
		if _, ok := pluginCatalogs[cand]; ok {
			pluginCatalogMu.RUnlock()
			return cand
		}
	}
	pluginCatalogMu.RUnlock()
	if primarySubtag(string(target)) == "zh" {
		return ZhCN
	}
	return EnUS
}

// Detect returns the effective active locale for the current environment and
// installed plugin catalogs.
func Detect() Locale {
	return EffectiveLocale(Auto)
}

// FallbackChain builds a deterministic, cycle-free multi-hop fallback sequence
// (bounded to 8 entries) for a requested locale tag:
//
//	requested -> plugin fallback chain -> CLDR macro/script relatives -> parent subtags -> built-in default -> secondary built-in
func FallbackChain(loc Locale) []Locale {
	const maxHops = 8
	start := loc
	if start == "" || strings.EqualFold(string(start), string(Auto)) {
		start = EffectiveLocale(Auto)
	} else if parsed, ok := ParseLocale(string(start)); ok {
		start = parsed
	} else {
		start = Normalize(string(start))
	}

	out := make([]Locale, 0, maxHops)
	seen := make(map[Locale]struct{}, maxHops)
	anchors := [2]Locale{EnUS, ZhCN}
	if primarySubtag(string(start)) == "zh" {
		anchors = [2]Locale{ZhCN, EnUS}
	}
	addWithLimit := func(cand Locale, limit int) {
		if cand == "" || cand == Auto || len(out) >= limit {
			return
		}
		if _, dup := seen[cand]; dup {
			return
		}
		seen[cand] = struct{}{}
		out = append(out, cand)
	}
	add := func(cand Locale) {
		// Reserve space for any built-in anchors not yet in out so hitting
		// maxHops can never drop the guaranteed built-in anchors.
		reserved := 0
		for _, a := range anchors {
			if _, ok := seen[a]; !ok && cand != a {
				reserved++
			}
		}
		addWithLimit(cand, maxHops-reserved)
	}

	add(start)
	if start == EnXA {
		addWithLimit(EnUS, maxHops)
		addWithLimit(ZhCN, maxHops)
		return out
	}

	// 1. Follow multi-hop plugin-declared fallback links safely.
	pluginCatalogMu.RLock()
	cur := start
	for range 4 {
		p, ok := pluginCatalogs[cur]
		if !ok || p.Fallback == "" {
			break
		}
		if _, dup := seen[p.Fallback]; dup {
			break
		}
		add(p.Fallback)
		cur = p.Fallback
	}
	pluginCatalogMu.RUnlock()

	// 2. CLDR regional & Chinese script affinity rules.
	low := strings.ToLower(string(start))
	switch {
	case low == "zh-hk" || low == "zh-mo" || strings.HasPrefix(low, "zh-hant-hk") || strings.HasPrefix(low, "zh-hant-mo"):
		add(Locale("zh-Hant"))
		add(Locale("zh-TW"))
		add(ZhCN)
	case low == "zh-tw" || low == "zh-hant" || strings.HasPrefix(low, "zh-hant"):
		add(Locale("zh-Hant"))
		add(Locale("zh-TW"))
		add(ZhCN)
	case strings.HasPrefix(low, "zh"):
		add(ZhCN)
	}

	// 3. Progressive BCP-47 right-subtag truncation (e.g. "pt-BR" -> "pt").
	parts := strings.Split(string(start), "-")
	for n := len(parts) - 1; n >= 1; n-- {
		parentRaw := strings.Join(parts[:n], "-")
		if parent, ok := ParseLocale(parentRaw); ok {
			add(parent)
		}
	}

	// 4. Guaranteed built-in anchors.
	addWithLimit(anchors[0], maxHops)
	addWithLimit(anchors[1], maxHops)
	return out
}

// M evaluates a localized ICU message with named variables and multi-hop fallback.
func M(loc Locale, key string, vars Vars) string {
	ensureCatalog()
	chain := FallbackChain(ResolveLocale(string(loc)))
	for _, step := range chain {
		if step == EnXA {
			if enTmpl, ok := catalog[EnUS][key]; ok {
				pseudo := PseudoLocalize(enTmpl)
				if res, err := FormatICU(EnUS, pseudo, vars, false); err == nil {
					return res
				}
				return pseudo
			}
			continue
		}

		pluginCatalogMu.RLock()
		pPack, hasPlugin := pluginCatalogs[step]
		var pluginMsg string
		if hasPlugin && pPack.Messages != nil {
			pluginMsg = pPack.Messages[key]
		}
		pluginCatalogMu.RUnlock()

		if pluginMsg != "" {
			if res, err := FormatICU(step, pluginMsg, vars, true); err == nil {
				return res
			}
			// Malformed third-party ICU string or unknown variable: isolate fault
			// to this single key and fall back to the next locale in chain.
		}

		if table, ok := catalog[step]; ok {
			if baseMsg, ok := table[key]; ok {
				if res, err := FormatICU(step, baseMsg, vars, false); err == nil {
					return res
				}
				return baseMsg
			}
		}
	}
	return key
}

// T looks up a localized template and formats optional named Vars or positional args.
// New callers should prefer M(loc, key, Vars{...}); positional args are mapped onto
// each built-in key's declared parameter order for full backwards compatibility.
func T(loc Locale, key string, args ...any) string {
	if len(args) == 0 {
		return M(loc, key, nil)
	}
	if len(args) == 1 {
		switch m := args[0].(type) {
		case Vars:
			return M(loc, key, m)
		case map[string]any:
			return M(loc, key, Vars(m))
		}
	}

	ensureCatalog()
	vars := make(Vars, len(args)*2)
	names := paramOrder[key]
	for i, a := range args {
		vars[strconv.Itoa(i)] = a
		if i < len(names) {
			vars[names[i]] = a
		}
	}
	return M(loc, key, vars)
}
