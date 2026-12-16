package plugin

import "github.com/Nwflower/reims-go/pkg/pluginproto"

// SemVer is a parsed MAJOR.MINOR.PATCH semantic version.
type SemVer = pluginproto.SemVer

// ParseSemVer parses "v1.2.3", "1.2", or "1.2.3-alpha.1".
func ParseSemVer(raw string) (SemVer, error) { return pluginproto.ParseSemVer(raw) }

// MatchesRange evaluates whether version satisfies a SemVer range expression.
func MatchesRange(version, expr string) bool { return pluginproto.MatchesRange(version, expr) }

// RangeRequiresAtLeast reports whether every version that satisfies expr is at
// least min.
func RangeRequiresAtLeast(expr, min string) bool { return pluginproto.RangeRequiresAtLeast(expr, min) }
