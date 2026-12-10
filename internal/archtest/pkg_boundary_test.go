package archtest

import (
	"strconv"
	"strings"
	"testing"
)

// zeroDepPrimitives lists public packages under pkg/ that enforce D5's zero
// business-dependency contract: they may import only the Go standard library
// and explicitly permitted platform/codec leaf packages, never internal/* or
// domain pkg/* packages.
var zeroDepPrimitives = map[string][]string{
	"pkg/atomicfile": {"golang.org/x/sys/"},
}

func TestZeroDepPrimitivesBoundary(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range sources(t) {
		if s.isTest() || isGeneratedGoSource(s) {
			continue
		}
		dir := s.dir()
		allowedPrefixes, tracked := zeroDepPrimitives[dir]
		if !tracked {
			continue
		}
		seen[dir] = true
		for _, imp := range s.file.Imports {
			if imp.Path == nil {
				continue
			}
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if isStdlibImport(p) || hasAnyPrefix(p, allowedPrefixes) {
				continue
			}
			t.Errorf("%s imports %q: D5 zero-dep primitive %s may only import stdlib or %v", s.rel, p, dir, allowedPrefixes)
		}
	}
	for dir := range zeroDepPrimitives {
		if !seen[dir] {
			t.Errorf("zeroDepPrimitives lists %s, which has no Go sources", dir)
		}
	}
}

func isStdlibImport(pkgPath string) bool {
	first := pkgPath
	if idx := strings.IndexByte(pkgPath, '/'); idx >= 0 {
		first = pkgPath[:idx]
	}
	return !strings.Contains(first, ".")
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
