package archtest

import (
	"go/ast"
	"sort"
	"testing"
)

// maxAppStructFields caps internal/app.App's top-level field count after Batch 3
// sub-controller decomposition so App cannot quietly regrow into a god struct.
const (
	maxAppStructFields        = 25
	maxGuestToolsServerFields = 35
	maxPackageProdFiles       = 25
)

type pkgBudget struct {
	maxFiles int
	maxLines int
}

// legacyPackageBudgets holds the exact file-count and line-count ratchet for
// pre-existing Go packages above maxPackageProdFiles. Values may only decrease
// and must be tightened whenever a package shrinks, then removed once <= 25.
var legacyPackageBudgets = map[string]pkgBudget{
	"internal/app":         {maxFiles: 106, maxLines: 27171},
	"internal/guesttools":  {maxFiles: 29, maxLines: 8280},
	"internal/host":        {maxFiles: 82, maxLines: 11685},
	"internal/macos/reims": {maxFiles: 41, maxLines: 7724},
	"internal/plugin":      {maxFiles: 42, maxLines: 13191},
}

// TestPackageBudget enforces struct field ceilings and the per-package
// production file/line ratchet.
func TestPackageBudget(t *testing.T) {
	prodFilesByPkg := map[string]int{}
	prodLinesByPkg := map[string]int{}
	appFields := 0
	guestToolsFields := 0
	for _, s := range sources(t) {
		if s.isTest() || isGeneratedGoSource(s) {
			continue
		}
		dir := s.dir()
		prodFilesByPkg[dir]++
		prodLinesByPkg[dir] += countSourceLines(s.raw)
		if s.rel == "internal/app/app.go" {
			appFields = countStructFields(s.file, "App")
		} else if s.rel == "internal/guesttools/server.go" {
			guestToolsFields = countStructFields(s.file, "Server")
		}
	}

	var dirs []string
	for dir := range prodFilesByPkg {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	seenLegacy := map[string]bool{}
	for _, dir := range dirs {
		files := prodFilesByPkg[dir]
		lines := prodLinesByPkg[dir]
		if budget, ok := legacyPackageBudgets[dir]; ok {
			seenLegacy[dir] = true
			if files > budget.maxFiles {
				t.Errorf("package %s has %d non-test Go files, exceeding recorded ceiling %d; split into a subpackage instead of growing it", dir, files, budget.maxFiles)
			}
			if lines > budget.maxLines {
				t.Errorf("package %s has %d non-test Go lines, exceeding recorded ceiling %d; split by responsibility instead of growing it", dir, lines, budget.maxLines)
			}
			if files <= maxPackageProdFiles {
				t.Errorf("package %s is now %d non-test Go files (<= %d); remove stale entry from legacyPackageBudgets", dir, files, maxPackageProdFiles)
			} else if files < budget.maxFiles || lines < budget.maxLines {
				t.Errorf("package %s is now %d files / %d lines (< recorded %d / %d); tighten legacyPackageBudgets", dir, files, lines, budget.maxFiles, budget.maxLines)
			}
			continue
		}
		if files > maxPackageProdFiles {
			t.Errorf("package %s has %d non-test Go files, exceeding hard budget %d; split into subpackages", dir, files, maxPackageProdFiles)
		}
	}
	for dir := range legacyPackageBudgets {
		if !seenLegacy[dir] {
			t.Errorf("legacyPackageBudgets contains missing package %s; remove stale entry", dir)
		}
	}

	if appFields == 0 {
		t.Fatal("could not locate internal/app.App struct in internal/app/app.go")
	}
	if appFields > maxAppStructFields {
		t.Errorf("internal/app.App has %d top-level fields, exceeding ceiling %d; group new state into a named sub-controller", appFields, maxAppStructFields)
	}
	if guestToolsFields == 0 {
		t.Fatal("could not locate internal/guesttools.Server struct in internal/guesttools/server.go")
	}
	if guestToolsFields > maxGuestToolsServerFields {
		t.Errorf("internal/guesttools.Server has %d top-level fields, exceeding ceiling %d; decompose into focused sub-structs", guestToolsFields, maxGuestToolsServerFields)
	}
}

func countStructFields(f *ast.File, structName string) int {
	total := 0
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name == nil || ts.Name.Name != structName {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok || st.Fields == nil {
			return false
		}
		for _, field := range st.Fields.List {
			if len(field.Names) == 0 {
				total++
			} else {
				total += len(field.Names)
			}
		}
		return false
	})
	return total
}
