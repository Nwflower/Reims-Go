package archtest

import (
	"go/ast"
	"sort"
	"testing"
)

// maxAppStructFields caps internal/app.App's top-level field count after Batch 3
// sub-controller decomposition so App cannot quietly regrow into a god struct.
const maxAppStructFields = 25

// TestPackageBudget enforces the App struct field ceiling and reports non-test
// Go file counts for large packages (> 25 prod files).
func TestPackageBudget(t *testing.T) {
	prodFilesByPkg := map[string]int{}
	appFields := 0
	for _, s := range sources(t) {
		if s.isTest() || isGeneratedGoSource(s) {
			continue
		}
		prodFilesByPkg[s.dir()]++
		if s.rel == "internal/app/app.go" {
			appFields = countStructFields(s.file, "App")
		}
	}
	var pkgs []string
	for dir, n := range prodFilesByPkg {
		if n > 25 {
			pkgs = append(pkgs, dir)
		}
	}
	sort.Strings(pkgs)
	for _, dir := range pkgs {
		t.Logf("observability: package %s has %d non-test Go files (target <= 25 after decomposition)", dir, prodFilesByPkg[dir])
	}
	if appFields == 0 {
		t.Fatal("could not locate internal/app.App struct in internal/app/app.go")
	}
	if appFields > maxAppStructFields {
		t.Errorf("internal/app.App has %d top-level fields, exceeding ceiling %d; group new state into a named sub-controller", appFields, maxAppStructFields)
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
