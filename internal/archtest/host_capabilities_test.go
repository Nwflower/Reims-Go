package archtest

import (
	"go/ast"
	"strings"
	"testing"
)

// D6. Host reports and update controls consume the platform boundary. A host
// capability cannot depend on a VM implementation or guest registration.
func TestHostCapabilitiesBoundary(t *testing.T) {
	for _, s := range sources(t) {
		if s.isTest() {
			continue
		}
		if isSubtree(s.dir(), "internal/host") {
			for _, path := range s.imports() {
				if path == "internal/driver" || path == "internal/plugin" || strings.HasPrefix(path, "internal/macos/") {
					t.Errorf("%s depends on %s", s.rel, path)
				}
			}
		}
		switch s.rel {
		case "internal/app/app.go", "internal/app/diagnostics_flow.go", "internal/app/appupdate_flow.go", "internal/app/host_report.go", "internal/cli/doctor.go", "internal/service/host/doctor.go":
			ast.Inspect(s.file, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && (sel.Sel.Name == "GOOS" || sel.Sel.Name == "GOARCH") {
					t.Errorf("%s should consume the host report", s.rel)
				}
				return true
			})
		}
	}
}
