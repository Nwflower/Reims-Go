package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// optFlagList implements flag.Value for repeatable `--opt key=value` driver options.
type optFlagList struct {
	entries []optEntry
}

type optEntry struct {
	key   string
	value any
}

func (o *optFlagList) String() string {
	parts := make([]string, 0, len(o.entries))
	for _, e := range o.entries {
		parts = append(parts, fmt.Sprintf("%s=%v", e.key, e.value))
	}
	return strings.Join(parts, ",")
}

func (o *optFlagList) Set(raw string) error {
	k, v, ok := strings.Cut(raw, "=")
	if !ok {
		return fmt.Errorf("invalid --opt %q: expected key=value", raw)
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return fmt.Errorf("invalid --opt %q: empty key", raw)
	}
	for _, existing := range o.entries {
		if existing.key == k {
			return fmt.Errorf("duplicate --opt key %q", k)
		}
	}
	o.entries = append(o.entries, optEntry{key: k, value: parseOptValue(v)})
	return nil
}

func parseOptValue(raw string) any {
	s := strings.TrimSpace(raw)
	if strings.EqualFold(s, "true") {
		return true
	}
	if strings.EqualFold(s, "false") {
		return false
	}
	if n, err := strconv.Atoi(s); err == nil && strconv.Itoa(n) == s {
		return n
	}
	return raw
}

// mergeOptFlags merges repeatable --opt entries into target, rejecting any key
// that conflicts with an explicitly passed top-level CLI flag.
func mergeOptFlags(target map[string]any, explicitTopLevel map[string]bool, opts *optFlagList) error {
	if opts == nil || len(opts.entries) == 0 {
		return nil
	}
	for _, e := range opts.entries {
		if explicitTopLevel[e.key] {
			return fmt.Errorf("conflicting option %q: specified both as top-level flag and --opt", e.key)
		}
		target[e.key] = e.value
	}
	return nil
}
