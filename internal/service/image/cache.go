package image

import "strings"

// CachedItem is a driver-agnostic metadata view of a cached installer image.
type CachedItem struct {
	Kind    string
	Version string
	Title   string
	Partial bool
}

// HasCompleteCached reports whether items contains a complete (non-partial)
// cached image matching (kind, version).
func HasCompleteCached(items []CachedItem, kind, version string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	version = strings.TrimSpace(version)
	if version == "" {
		return false
	}
	for _, c := range items {
		if c.Partial || !strings.EqualFold(c.Kind, kind) {
			continue
		}
		switch kind {
		case "offline":
			if c.Version != "" && strings.EqualFold(c.Version, version) {
				return true
			}
		case "online":
			if !strings.EqualFold(version, "latest") && MatchesOnlineTitle(c.Title, version) {
				return true
			}
		}
	}
	return false
}

// MatchesOnlineTitle reports whether an online installer title matches target
// (case-insensitive, stripping a leading "macOS " prefix and normalizing spaces).
func MatchesOnlineTitle(title, target string) bool {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(title))
	name = strings.TrimPrefix(name, "macos ")
	return name == t || strings.ReplaceAll(name, " ", "-") == t
}
