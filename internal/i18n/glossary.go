package i18n

import (
	"strings"

	"golang.org/x/text/language"
)

// GuestLocaleFromPrevLang converts OpenCore's prev-lang:kbd to a guest locale.
// Keep explicit regions so FallbackChain can apply the pack's own preferences.
func GuestLocaleFromPrevLang(prevLang string) Locale {
	raw, _, _ := strings.Cut(prevLang, ":")
	if strings.TrimSpace(raw) == "" {
		return ZhCN
	}
	loc, ok := ParseLocale(raw)
	if !ok {
		return EnUS
	}
	switch loc {
	case "zh-Hant", "zh-Hant-TW":
		return "zh-TW"
	case "zh-MO", "zh-Hant-HK", "zh-Hant-MO":
		return "zh-HK"
	}
	if strings.Contains(string(loc), "-") {
		return loc
	}

	// For a bare language, prefer an exact pack, then its likely region,
	// then the lexically first matching pack (map order is unspecified).
	likely := loc
	if tag, err := language.Parse(string(loc)); err == nil {
		if region, confidence := tag.Region(); confidence != language.No {
			likely = Locale(string(loc) + "-" + region.String())
		}
	}
	pluginCatalogMu.RLock()
	defer pluginCatalogMu.RUnlock()
	if _, ok := pluginCatalogs[loc]; ok {
		return loc
	}
	if _, ok := pluginCatalogs[likely]; ok {
		return likely
	}
	var match Locale
	for candidate := range pluginCatalogs {
		if primarySubtag(string(candidate)) == string(loc) && (match == "" || candidate < match) {
			match = candidate
		}
	}
	if match != "" {
		return match
	}
	return likely
}

// IsCJKLocale reports whether loc uses Chinese, Japanese, or Korean typography
// conventions (such as corner brackets 「...」 around UI target labels).
func IsCJKLocale(loc Locale) bool {
	switch primarySubtag(string(ResolveLocale(string(loc)))) {
	case "zh", "ja", "ko":
		return true
	default:
		return false
	}
}

// FormatGuestTerm resolves an Apple macOS UI term (e.g. "macos.diskUtility")
// in the host's UI language and appends the guest label when it differs
// after per-key fallback through the active language packs and built-ins
// (e.g. 「磁盘工具 (Disk Utility)」 or "Disk Utility (磁盘工具)").
func FormatGuestTerm(hostLoc Locale, guestPrevLang, key string, bracketed bool) string {
	resolvedHost := ResolveLocale(string(hostLoc))
	hostTerm := T(resolvedHost, key)

	var combined string
	if strings.TrimSpace(guestPrevLang) != "" {
		guestLoc := GuestLocaleFromPrevLang(guestPrevLang)
		// For pseudo-locale en-XA, compare base English term unless guest is non-English.
		guestTerm := T(guestLoc, key)
		baseHostTerm := hostTerm
		if resolvedHost == EnXA {
			baseHostTerm = T(EnUS, key)
		}
		if guestTerm != "" && !strings.EqualFold(baseHostTerm, guestTerm) {
			combined = hostTerm + " (" + guestTerm + ")"
		}
	}
	if combined == "" {
		combined = hostTerm
	}
	if bracketed && IsCJKLocale(resolvedHost) {
		return "「" + combined + "」"
	}
	return combined
}
