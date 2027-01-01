package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"
	"testing"
)

// Only registry owns both VM documents, including disposable registries.
func TestNeverWriteVMTomlDirectly(t *testing.T) {
	for _, s := range sources(t) {
		if s.isTest() || isGeneratedGoSource(s) || s.dir() == "internal/macos/registry" {
			continue
		}
		vmTomlVars := collectVMTomlPathVars(s.file)
		osName := findImportAlias(s.file, "os")
		atomicName := findImportAlias(s.file, "github.com/Nwflower/reims-go/pkg/atomicfile")
		ast.Inspect(s.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			target := fileWriteTarget(call, osName, atomicName)
			if target != nil && exprReferencesVMToml(target, vmTomlVars) {
				pos := fileSet.Position(call.Pos())
				t.Errorf("%s:%d: write vm.toml and vms.toml only through internal/macos/registry", s.rel, pos.Line)
			}
			return true
		})
	}
}

func collectVMTomlPathVars(f *ast.File) map[string]bool {
	vars := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range node.Rhs {
				if i >= len(node.Lhs) {
					break
				}
				if id, ok := node.Lhs[i].(*ast.Ident); ok && exprReferencesVMToml(rhs, vars) {
					vars[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			for i, val := range node.Values {
				if i >= len(node.Names) {
					break
				}
				if exprReferencesVMToml(val, vars) {
					vars[node.Names[i].Name] = true
				}
			}
		}
		return true
	})
	return vars
}

func exprReferencesVMToml(expr ast.Expr, vars map[string]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		switch v := n.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if unq, err := strconv.Unquote(v.Value); err == nil {
					switch strings.ToLower(path.Base(strings.ReplaceAll(unq, `\`, "/"))) {
					case "vm.toml", "vms.toml":
						found = true
					}
				}
			}
		case *ast.Ident:
			if vars[v.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

func fileWriteTarget(call *ast.CallExpr, osName, atomicName string) ast.Expr {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	if pkg.Name == atomicName && (sel.Sel.Name == "Write" || sel.Sel.Name == "WriteJSON") {
		return call.Args[0]
	}
	if pkg.Name != osName {
		return nil
	}
	switch sel.Sel.Name {
	case "WriteFile", "Create", "Truncate":
		return call.Args[0]
	case "OpenFile":
		if len(call.Args) >= 2 && exprHasWriteFlag(call.Args[1]) {
			return call.Args[0]
		}
	case "Rename", "Link", "Symlink":
		if len(call.Args) >= 2 {
			return call.Args[1]
		}
	}
	return nil
}

func TestVMTomlWriteTargets(t *testing.T) {
	for expression, want := range map[string]bool{
		`fs.WriteFile(filepath.Join(dir, "vm.toml"), data, 0600)`:      true,
		`safe.Write("config/reims-ctl/vms.toml", data, 0600)`:          true,
		`fs.OpenFile("D:\\VM\\VMS.TOML", fs.O_CREATE|fs.O_RDWR, 0600)`: true,
		`fs.Rename(tmp, "vm.toml")`:                                    true,
		`fs.OpenFile("vm.toml", fs.O_RDONLY, 0)`:                       false,
		`safe.Write("vms.toml.lock", data, 0600)`:                      false,
		`safe.Write("xvm.toml", data, 0600)`:                           false,
	} {
		e, err := parser.ParseExpr(expression)
		if err != nil {
			t.Fatal(err)
		}
		target := fileWriteTarget(e.(*ast.CallExpr), "fs", "safe")
		if got := target != nil && exprReferencesVMToml(target, nil); got != want {
			t.Errorf("%s matched=%v, want %v", expression, got, want)
		}
	}
}

func exprHasWriteFlag(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "O_WRONLY", "O_RDWR", "O_CREATE", "O_TRUNC", "O_APPEND":
				found = true
			}
		}
		return !found
	})
	return found
}
