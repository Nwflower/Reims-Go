package archtest

import (
	"strings"
	"testing"
)

// maxFileLines is the stop line for hand-written Go files (D1). A file
// approaching this limit should be split by responsibility instead of extended.
const maxFileLines = 750

// oversizeGoFiles records pre-existing files above maxFileLines at their exact
// ceiling. The baseline has been ratcheted down to zero; keep this map empty
// and split any file approaching maxFileLines by responsibility.
var oversizeGoFiles = map[string]int{}

func isGeneratedGoSource(src source) bool {
	if strings.HasSuffix(src.rel, "_gen.go") {
		return true
	}
	head := src.raw
	if len(head) > 512 {
		head = head[:512]
	}
	return strings.Contains(head, "Code generated") && strings.Contains(head, "DO NOT EDIT.")
}

func countSourceLines(raw string) int {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	if norm == "" {
		return 0
	}
	return strings.Count(norm, "\n") + 1
}

func TestFileSizeStopLine(t *testing.T) {
	seen := make(map[string]bool, len(oversizeGoFiles))
	for _, src := range sources(t) {
		if isGeneratedGoSource(src) {
			continue
		}
		lines := countSourceLines(src.raw)
		ceiling, allowed := oversizeGoFiles[src.rel]
		if allowed {
			seen[src.rel] = true
			if lines > ceiling {
				t.Errorf("%s has %d lines, exceeding its recorded ceiling %d (stop line %d); split by responsibility instead of growing it", src.rel, lines, ceiling, maxFileLines)
			} else if lines <= maxFileLines {
				t.Errorf("%s is now %d lines (<= %d); remove its stale entry from oversizeGoFiles", src.rel, lines, maxFileLines)
			} else if lines < ceiling {
				t.Errorf("%s is now %d lines (< recorded ceiling %d); lower its entry in oversizeGoFiles to tighten the ratchet", src.rel, lines, ceiling)
			}
			continue
		}
		if lines > maxFileLines {
			t.Errorf("%s has %d lines, over the %d-line stop line; split by responsibility", src.rel, lines, maxFileLines)
		}
	}
	for rel := range oversizeGoFiles {
		if !seen[rel] {
			t.Errorf("oversizeGoFiles contains missing or generated file %s; remove the stale entry", rel)
		}
	}
}
