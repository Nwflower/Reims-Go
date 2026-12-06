package archtest

import (
	"go/ast"
	"strings"
	"testing"
)

// A function that only tests call is a second implementation the product does
// not run: delete it and test the one it does run. pkg/ is public API and
// internal/testutil exists for tests, so both are exempt. Exported methods are
// too, since interfaces and the Wails bindings call them.
func TestProductCodeHasNoUncalledFunctions(t *testing.T) {
	type decl struct {
		src source
		fn  *ast.FuncDecl
	}
	decls := map[string]decl{} // "<dir>.<name>"
	used := map[string]bool{}

	for _, s := range sources(t) {
		if s.isTest() {
			continue
		}
		imports := s.imports()
		for _, d := range s.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			self := ""
			if fn != nil {
				self = s.dir() + "." + fn.Name.Name
				checked := strings.HasPrefix(s.rel, "internal/") && !strings.HasPrefix(s.rel, "internal/testutil/") || strings.HasPrefix(s.rel, "scripts/i18ngen/")
				entry := fn.Name.Name == "main" || fn.Name.Name == "init" || fn.Name.Name == "_"
				if fn.Doc != nil {
					for _, comment := range fn.Doc.List {
						// cgo callbacks are called from native code, not the Go AST.
						entry = entry || comment.Text == "//export "+fn.Name.Name
					}
				}
				if checked && !entry && (fn.Recv == nil || !fn.Name.IsExported()) {
					decls[self] = decl{s, fn}
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if x, ok := n.X.(*ast.Ident); ok {
						if dir, ok := imports[x.Name]; ok {
							used[dir+"."+n.Sel.Name] = true
							return false
						}
					}
				case *ast.Ident:
					// The declaration's own name and recursion are not callers.
					if key := s.dir() + "." + n.Name; key != self {
						used[key] = true
					}
				}
				return true
			})
		}
	}
	for key, d := range decls {
		if !used[key] {
			t.Errorf("%s: no product code calls %s", fileSet.Position(d.fn.Pos()), d.fn.Name.Name)
		}
	}
}
