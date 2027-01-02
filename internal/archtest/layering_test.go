package archtest

import (
	"go/ast"
	"strconv"
	"strings"
	"testing"
)

// The reviewed Wails contract still exposes native DTOs. Register only its
// compiler-generated mirrors, with a tighter type-only boundary below.
var bindingMirrors = map[string]string{
	"internal/corehost":    "internal/corehost/dispatch_gen.go",
	"internal/uishell/app": "internal/uishell/app/proxy_gen.go",
}

func init() {
	for dir, file := range bindingMirrors {
		macosSourceFiles[dir] = []string{file}
	}
}

func TestNativeBindingTypesOnly(t *testing.T) {
	allowed := map[string]string{
		"installer": " Cached Release ",
		"opencore":  " SMBIOSIdentity ",
		"reims":     " SetOpts ExtraDevice CreateOpts VMDetail USBStatus ValidationIssue ",
	}
	for _, s := range sources(t) {
		file, ok := bindingMirrors[s.dir()]
		if !ok {
			continue
		}
		for alias, path := range s.imports() {
			if !isMacOSDir(path) {
				continue
			}
			if s.rel != file || !isGeneratedGoSource(s) || path != "internal/macos/"+alias || allowed[alias] == "" {
				t.Errorf("%s: forbidden native import %s", s.rel, path)
			}
			ast.Inspect(s.file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias && !strings.Contains(allowed[alias], " "+sel.Sel.Name+" ") {
					t.Errorf("%s: unexpected native symbol %s.%s", s.rel, alias, sel.Sel.Name)
				}
				return true
			})
		}
	}
}

func isSubtree(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, root+"/")
}

// packageTier assigns every repository package to a downward-only architectural
// tier so lower layers cannot silently pull in orchestration or entrypoint code.
//
//	0: pkg/*              (public zero-domain-dep contracts & primitives)
//	1: leaf internal/*    (config, host, netproxy, fetch, qmp, control, etc.)
//	2: domain internal/*  (driver, runtime, plugin, guesttools, lifecycle, macos)
//	3: internal/service/* (shared GUI/CLI/control application services)
//	4: entrypoints        (main, internal/cli/..., internal/app/...)
func packageTier(dir string) int {
	switch {
	case isSubtree(dir, "pkg"):
		return 0
	case dir == "internal/corehost/protocol", dir == "internal/contracts/driver", dir == "internal/linux/vmmproto",
		dir == "internal/updatesupport", dir == "internal/host/window", dir == "internal/host/paging":
		return 1
	case dir == "cmd/gen-uiproxy" || dir == "internal/corehost" || dir == "internal/desktopcore" || isSubtree(dir, "internal/uishell"):
		return 4
	case dir == "." || dir == "internal/uihost/wailsadapter" || isSubtree(dir, "internal/app") || isSubtree(dir, "internal/cli") ||
		isSubtree(dir, "internal/hostcli") || isSubtree(dir, "cmd/reims-host") || isSubtree(dir, "cmd/reims-native-agent"):
		return 4
	case isSubtree(dir, "internal/service"):
		return 3
	case isSubtree(dir, "internal/driver") ||
		isSubtree(dir, "internal/runtime") ||
		isSubtree(dir, "internal/plugin") ||
		isSubtree(dir, "internal/guesttools") ||
		isSubtree(dir, "internal/appwindow") ||
		isSubtree(dir, "internal/lifecycle") ||
		isSubtree(dir, "internal/datamigrate") ||
		isSubtree(dir, "internal/dataroot") ||
		isSubtree(dir, "internal/linux") ||
		isSubtree(dir, "internal/android") ||
		isSubtree(dir, "internal/nativemode/displayctl") ||
		isSubtree(dir, "internal/nativemode/handoff") ||
		isSubtree(dir, "internal/nativemode/qemuadapter") ||
		isSubtree(dir, "internal/nativemode/supervisor") ||
		isSubtree(dir, "internal/nativemode/vmmadapter") ||
		isMacOSDir(dir):
		return 2
	case isSubtree(dir, "internal/config") ||
		isSubtree(dir, "internal/console") ||
		isSubtree(dir, "internal/control") ||
		isSubtree(dir, "internal/coreipc") ||
		isSubtree(dir, "internal/corectl") ||
		isSubtree(dir, "internal/distro") ||
		isSubtree(dir, "internal/downloader") ||
		isSubtree(dir, "internal/envutil") ||
		isSubtree(dir, "internal/executil") ||
		isSubtree(dir, "internal/fetch") ||
		isSubtree(dir, "internal/filelock") ||
		isSubtree(dir, "internal/host") ||
		isSubtree(dir, "internal/i18n") ||
		isSubtree(dir, "internal/nativemode/budget") ||
		isSubtree(dir, "internal/nativemode/cleanlogin") ||
		isSubtree(dir, "internal/nativemode/firstframe") ||
		isSubtree(dir, "internal/nativemode/journal") ||
		isSubtree(dir, "internal/nativemode/linuxhost") ||
		isSubtree(dir, "internal/nativemode/overlay") ||
		isSubtree(dir, "internal/nativemode/prociso") ||
		isSubtree(dir, "internal/nativemode/reclaim") ||
		isSubtree(dir, "internal/nativemode/reimsos") ||
		isSubtree(dir, "internal/netproxy") ||
		isSubtree(dir, "internal/networkmsg") ||
		isSubtree(dir, "internal/packetbridge") ||
		isSubtree(dir, "internal/privsock") ||
		isSubtree(dir, "internal/qmp") ||
		isSubtree(dir, "internal/secretstore") ||
		isSubtree(dir, "internal/selfupdate") ||
		isSubtree(dir, "internal/syncutil") ||
		isSubtree(dir, "internal/thumb") ||
		isSubtree(dir, "internal/tray") ||
		dir == "internal/uihost" ||
		isSubtree(dir, "internal/version") ||
		isSubtree(dir, "internal/vmstart") ||
		isSubtree(dir, "locales"):
		return 1
	default:
		return -1
	}
}

func TestUIHostBoundary(t *testing.T) {
	imports := map[string][]string{}
	for _, s := range sources(t) {
		if s.isTest() {
			continue
		}
		for _, imp := range s.file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			imports[s.dir()] = append(imports[s.dir()], path)
		}
	}
	seen := map[string]bool{}
	var visit func(string, string)
	visit = func(dir, chain string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		for _, path := range imports[dir] {
			if isSubtree(path, "github.com/wailsapp/wails/v2") || isSubtree(path, modulePath+"/internal/uihost/wailsadapter") {
				t.Errorf("desktop dependency in UI-independent code: %s -> %s", chain, path)
			} else if next, ok := strings.CutPrefix(path, modulePath+"/"); ok {
				visit(next, chain+" -> "+next)
			}
		}
	}
	visit("internal/app", "internal/app")
	visit("internal/corehost", "internal/corehost")
	for dir := range imports {
		if isSubtree(dir, "internal/app") || dir == "internal/uihost" {
			visit(dir, dir)
		}
	}
}

// legacyCrossTierEdges records exact pre-existing production import edges that
// cross a stricter boundary (shrink-only ratchet; now empty).
var legacyCrossTierEdges = map[string]string{}

func moduleImportPaths(s source) []string {
	var out []string
	for _, imp := range s.file.Imports {
		if imp.Path == nil {
			continue
		}
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || !strings.HasPrefix(p, modulePath+"/") {
			continue
		}
		out = append(out, strings.TrimPrefix(p, modulePath+"/"))
	}
	return out
}

func TestPackageLayeringDAG(t *testing.T) {
	seenLegacy := map[string]bool{}
	for _, s := range sources(t) {
		if s.isTest() || strings.HasPrefix(s.rel, "scripts/") {
			continue
		}
		fromDir := s.dir()
		if isSubtree(fromDir, "internal/testutil") {
			continue
		}
		fromTier := packageTier(fromDir)
		if fromTier < 0 {
			t.Errorf("%s belongs to unregistered package %s; assign an explicit architectural tier in packageTier", s.rel, fromDir)
			continue
		}
		for _, toDir := range moduleImportPaths(s) {
			// Production code may never import internal/testutil.
			if isSubtree(toDir, "internal/testutil") {
				t.Errorf("%s imports test-only package %s", s.rel, toDir)
				continue
			}
			// CLI and desktop shell are peer entrypoints and must stay mutually
			// independent; share launch/window contracts via lower tiers.
			if isSubtree(fromDir, "internal/cli") && isSubtree(toDir, "internal/app") {
				t.Errorf("%s imports %s; CLI must not depend on the Wails desktop shell", s.rel, toDir)
				continue
			}
			if isSubtree(fromDir, "internal/app") && isSubtree(toDir, "internal/cli") {
				t.Errorf("%s imports %s; Wails desktop shell must not depend on internal/cli", s.rel, toDir)
				continue
			}
			toTier := packageTier(toDir)
			if toTier < 0 {
				t.Errorf("%s imports unregistered package %s; assign an explicit architectural tier in packageTier", s.rel, toDir)
				continue
			}
			edge := fromDir + "->" + toDir
			if _, listed := legacyCrossTierEdges[edge]; listed {
				seenLegacy[edge] = true
				continue
			}
			if toTier > fromTier {
				t.Errorf("%s (tier %d) imports higher-tier package %s (tier %d)", s.rel, fromTier, toDir, toTier)
				continue
			}
			// internal/runtime must stay independent of internal/plugin/*.
			if isSubtree(fromDir, "internal/runtime") && isSubtree(toDir, "internal/plugin") {
				t.Errorf("%s imports %s; runtime must not add new dependencies on plugin packages", s.rel, toDir)
			}
		}
	}
	for edge := range legacyCrossTierEdges {
		if !seenLegacy[edge] {
			t.Errorf("legacyCrossTierEdges entry %s is gone; remove it to tighten the layering ratchet", edge)
		}
	}
}
