package archtest

import (
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/uihost"
	proxy "github.com/Nwflower/reims-go/internal/uishell/app"
)

func wailsType(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return wailsType(t.Elem())
	case reflect.Slice:
		return "Array<" + wailsType(t.Elem()) + ">"
	case reflect.Map:
		return "Record<" + wailsType(t.Key()) + ", " + wailsType(t.Elem()) + ">"
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	case reflect.Int:
		return "number"
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return "any"
		}
	}
	return t.String()
}

func TestDesktopRPCContract(t *testing.T) {
	// Compare complete generated sources, including argument names, wire
	// method names, decoding order, direct calls and the exact error shape.
	cmd := executil.CommandHidden(t.Context(), "go", "run", "./cmd/gen-uiproxy", "--check")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var dispatched []string
	for _, src := range sources(t) {
		if src.rel != "internal/corehost/dispatch_gen.go" {
			continue
		}
		ast.Inspect(src.file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok || spec.Names[0].Name != "dispatch" {
				return true
			}
			for _, entry := range spec.Values[0].(*ast.CompositeLit).Elts {
				key := entry.(*ast.KeyValueExpr).Key.(*ast.BasicLit)
				name, err := strconv.Unquote(key.Value)
				if err != nil {
					t.Fatal(err)
				}
				dispatched = append(dispatched, name)
			}
			return false
		})
	}
	remote := uihost.RemoteAppMethods()
	slices.Sort(remote)
	if !slices.Equal(remote, dispatched) {
		t.Fatalf("dispatch keys differ from the %d approved bindings", len(remote))
	}
	core, view := reflect.TypeFor[*app.App](), reflect.TypeFor[*proxy.App]()
	if err := uihost.ValidateRemoteBindingSignatures(view); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../frontend/wailsjs/go/app/App.d.ts")
	if err != nil {
		t.Fatal(err)
	}
	declarations := map[string]int{}
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "export function ") {
			declarations[line]++
		}
	}
	for m := range core.Methods() {
		p, ok := view.MethodByName(m.Name)
		if !ok || p.Type.NumIn() != m.Type.NumIn() || p.Type.NumOut() != m.Type.NumOut() {
			t.Fatalf("proxy mismatch: %s", m.Name)
		}
		var args []string
		for i := 1; i < m.Type.NumIn(); i++ {
			if p.Type.In(i) != m.Type.In(i) {
				t.Errorf("%s parameter %d mismatch", m.Name, i)
			}
			args = append(args, fmt.Sprintf("arg%d:%s", i, wailsType(m.Type.In(i))))
		}
		result := "void"
		for i := range m.Type.NumOut() {
			if p.Type.Out(i) != m.Type.Out(i) {
				t.Errorf("%s result %d mismatch", m.Name, i)
			}
			if m.Type.Out(i) != reflect.TypeFor[error]() {
				result = wailsType(m.Type.Out(i))
			}
		}
		want := fmt.Sprintf("export function %s(%s):Promise<%s>;", m.Name, strings.Join(args, ","), result)
		if declarations[want] != 1 {
			t.Errorf("expected exactly one declaration: %s", want)
		}
		delete(declarations, want)
	}
	for line := range declarations {
		t.Errorf("unexpected Wails declaration: %s", line)
	}
}

func TestRemoteBindings(t *testing.T) {
	if err := uihost.ValidateRemoteBindingSignatures(reflect.TypeFor[*app.App]()); err != nil {
		t.Fatal(err)
	}
}

// TestWindowBindingsMatch keeps the methods App exposes to the window in step
// with the frontend: Wails exposes every exported method, so each one needs a
// caller, and frontend/wailsjs must be regenerated after a change
// (wails generate module).
func TestWindowBindingsMatch(t *testing.T) {
	generated := map[string]bool{}
	raw, err := os.ReadFile("../../frontend/wailsjs/go/app/App.d.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`export function (\w+)\(`).FindAllStringSubmatch(string(raw), -1) {
		generated[m[1]] = true
	}

	used := map[string]bool{}
	call := regexp.MustCompile(`\bapi\.(\w+)`)
	err = filepath.WalkDir("../../frontend/src", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(filepath.Ext(p), ".ts") {
			return err
		}
		src, err := os.ReadFile(p)
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			used[m[1]] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	exported := map[string]bool{}
	for _, s := range sources(t) {
		if s.rel == "main.go" || s.rel == "main_desktop_other.go" {
			ast.Inspect(s.file, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					used[sel.Sel.Name] = true
				}
				return true
			})
		}
		if s.isTest() || s.dir() != "internal/app" {
			continue
		}
		for _, decl := range s.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); ok && id.Name == "App" {
				exported[fn.Name.Name] = true
			}
		}
	}
	if len(exported) < 100 || len(generated) < 100 {
		t.Fatalf("found only %d App methods and %d generated bindings", len(exported), len(generated))
	}
	for name := range exported {
		if !used[name] {
			t.Errorf("the window never calls App.%s: delete or unexport it", name)
		}
		if !generated[name] {
			t.Errorf("App.%s is missing from frontend/wailsjs: run wails generate module", name)
		}
	}
	for name := range generated {
		if !exported[name] {
			t.Errorf("frontend/wailsjs still has App.%s: run wails generate module", name)
		}
	}
}
