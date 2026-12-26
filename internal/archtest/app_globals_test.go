package archtest

import (
	"go/ast"
	"go/token"
	"testing"
)

// appMutableGlobals tracks pre-existing package-level mutable business state in
// internal/app. The baseline has been ratcheted down to zero; keep this map
// empty and attach all new business state to App or a sub-controller.
var appMutableGlobals = map[string]string{}

// appAllowedGlobals lists non-business package globals in internal/app:
// process-unique OS hooks, embedded read-only tables, and test-seam overrides.
var appAllowedGlobals = map[string]string{
	"internal/app/application_menu_darwin.go:nativeMenuOwner":        "process-unique macOS NSApplication delegate owner",
	"internal/app/autoinstall_flow.go:autoInstallWatchInterval":      "test-overrideable poll interval",
	"internal/app/computer_use_held.go:heldInputIdleTimeout":         "test-overrideable idle timeout",
	"internal/app/computer_use_held.go:heldReleaseRetryTimeout":      "test-overrideable retry timeout",
	"internal/app/confirm_flow.go:confirmPromptTimeout":              "test-overrideable confirmation timeout",
	"internal/app/confirm_flow.go:protectedPhaseDenialCooldown":      "test-overrideable denial cooldown",
	"internal/app/elevate_flow.go:elevatePromptTimeout":              "test-overrideable elevation timeout",
	"internal/app/hypervisor_flow.go:inspectHostForHypervisor":       "test seam",
	"internal/app/hypervisor_flow.go:setHypervisorBootElevatedFn":    "test seam",
	"internal/app/hypervisor_flow.go:recordPendingHypervisorBootFn":  "test seam",
	"internal/app/hypervisor_flow.go:openWindowsCoreIsolationHostFn": "test seam",
	"internal/app/license.go:embeddedLicenses":                       "one-time embedded license text registered from main",
	"internal/app/plugin_bridge_events.go:panelEventPermissions":     "read-only event permission lookup table",
	"internal/app/vm_monitor.go:vmMonitorStopTimeout":                "test-overrideable stop timeout",
	"internal/app/vm_monitor.go:vmMonitorPollTimeout":                "test-overrideable poll timeout",
}

func TestAppPackageGlobalsRatchet(t *testing.T) {
	seenMutable := map[string]bool{}
	seenAllowed := map[string]bool{}

	for _, s := range sources(t) {
		if s.isTest() || !isSubtree(s.dir(), "internal/app") {
			continue
		}
		for _, decl := range s.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if ident.Name == "_" {
						continue
					}
					var val ast.Expr
					if i < len(vs.Values) {
						val = vs.Values[i]
					}
					if isImmutableGlobalInit(val) {
						continue
					}
					key := s.rel + ":" + ident.Name
					if _, ok := appMutableGlobals[key]; ok {
						seenMutable[key] = true
						continue
					}
					if _, ok := appAllowedGlobals[key]; ok {
						seenAllowed[key] = true
						continue
					}
					pos := fileSet.Position(ident.Pos())
					t.Errorf("%s:%d: new package-level var %q in internal/app; attach state to App or a sub-controller instead", s.rel, pos.Line, ident.Name)
				}
			}
		}
	}

	for key := range appMutableGlobals {
		if !seenMutable[key] {
			t.Errorf("appMutableGlobals entry %s no longer exists; remove it to tighten the ratchet", key)
		}
	}
	for key := range appAllowedGlobals {
		if !seenAllowed[key] {
			t.Errorf("appAllowedGlobals entry %s no longer exists; remove it", key)
		}
	}
}

func isImmutableGlobalInit(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		switch id.Name + "." + sel.Sel.Name {
		case "errors.New", "fmt.Errorf", "regexp.MustCompile", "regexp.MustCompilePOSIX", "syscall.NewLazyDLL", "windows.NewLazySystemDLL":
			return true
		}
	}
	// Handles `dllVar.NewProc("...")` Win32 lazy procedure bindings.
	return sel.Sel.Name == "NewProc"
}
