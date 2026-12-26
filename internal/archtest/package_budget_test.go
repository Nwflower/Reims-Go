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
	maxAppProdMethods         = 693
	maxGuestToolsServerFields = 35
	maxPackageProdFiles       = 25
)

type pkgBudget struct {
	maxFiles int
	maxLines int
}

// legacyPackageBudgets holds upper-bound ceilings for pre-existing Go packages
// above maxPackageProdFiles. Shrinking a package never fails CI; ceilings are
// tightened periodically after refactors and removed once <= maxPackageProdFiles.
var legacyPackageBudgets = map[string]pkgBudget{
	"internal/app":         {maxFiles: 103, maxLines: 26141},
	"internal/host":        {maxFiles: 84, maxLines: 12339},
	"internal/macos/reims": {maxFiles: 41, maxLines: 7532},
	"internal/plugin":      {maxFiles: 42, maxLines: 12869},
}

// TestPackageBudget enforces struct field ceilings, *App method ceiling, and
// per-package upper bounds without penalizing shrinkages or parallel refactors.
func TestPackageBudget(t *testing.T) {
	prodFilesByPkg := map[string]int{}
	prodLinesByPkg := map[string]int{}
	appFields := 0
	appMethods := 0
	guestToolsFields := 0
	for _, s := range sources(t) {
		if s.isTest() || isGeneratedGoSource(s) {
			continue
		}
		dir := s.dir()
		prodFilesByPkg[dir]++
		prodLinesByPkg[dir] += countSourceLines(s.raw)
		if dir == "internal/app" {
			appMethods += countReceiverMethods(s.file, "App")
		}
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
				t.Errorf("package %s has %d non-test Go files, exceeding ceiling %d; split into a subpackage instead of growing it", dir, files, budget.maxFiles)
			}
			if lines > budget.maxLines {
				t.Errorf("package %s has %d non-test Go lines, exceeding ceiling %d; split by responsibility instead of growing it", dir, lines, budget.maxLines)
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
	if appMethods > maxAppProdMethods {
		t.Errorf("internal/app.App has %d production methods, exceeding ceiling %d; extract behavior into a dedicated package or service instead of slicing files", appMethods, maxAppProdMethods)
	}
	if guestToolsFields == 0 {
		t.Fatal("could not locate internal/guesttools.Server struct in internal/guesttools/server.go")
	}
	if guestToolsFields > maxGuestToolsServerFields {
		t.Errorf("internal/guesttools.Server has %d top-level fields, exceeding ceiling %d; decompose into focused sub-structs", guestToolsFields, maxGuestToolsServerFields)
	}
}

func countReceiverMethods(f *ast.File, typeName string) int {
	total := 0
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		expr := fn.Recv.List[0].Type
		if star, ok := expr.(*ast.StarExpr); ok {
			expr = star.X
		}
		if id, ok := expr.(*ast.Ident); ok && id.Name == typeName {
			total++
		}
	}
	return total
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
