package archtest

import (
	"go/ast"
	"testing"
)

// renameOwners move something atomicfile cannot write: a directory, an image or
// download too large for memory, a rotated log, the running executable, or
// several files that must change together.
var renameOwners = map[string]bool{
	"internal/android/androiddriver/adb.go":           true, // platform-tools directory atomic publish
	"internal/app/ui_health.go":                       true, // log rotation
	"internal/distro/qcow2.go":                        true, // disk image conversion
	"pkg/sparsefile/copy.go":                          true, // sparse disk image copy
	"internal/fetch/fetch.go":                         true, // download
	"internal/fetch/validated.go":                     true, // validated restore image download
	"internal/macos/arm64driver/driver.go":            true, // VM directory atomic delete staging
	"internal/macos/arm64driver/first_boot_disk.go":   true, // sealed raw disk replaces an interrupted first boot
	"internal/macos/installer/accelerated.go":         true, // download
	"internal/macos/installer/hfs_image.go":           true, // disk image
	"internal/macos/installer/oc_cache.go":            true, // download
	"internal/macos/installer/recovery.go":            true, // download
	"internal/macos/installer/restore_image_other.go": true, // large IPSW download
	"internal/macos/opencore/image.go":                true, // disk image with rollback
	"internal/macos/reims/disk_import.go":             true, // disk image with rollback
	"internal/macos/reims/suspend_fileops_other.go":   true, // state and metadata commit together
	"internal/macos/reims/suspend_fileops_windows.go": true, // state and metadata commit together
	"internal/plugin/broker.go":                       true, // log rotation
	"internal/plugin/market/pack.go":                  true, // archive
	"internal/plugin/package_rename_other.go":         true, // plugin directory
	"internal/plugin/package_rename_windows.go":       true, // plugin directory
	"internal/runtime/runtime.go":                     true, // runtime directory
	"internal/selfupdate/download.go":                 true, // extracted update executable moved from staging dir
	"internal/service/guestlink/delivery.go":          true, // shared file up to 2 GiB
	"internal/selfupdate/selfupdate.go":               true, // running executable
	"pkg/atomicfile/retry_other.go":                   true, // atomicfile replacement implementation (D5)
	"pkg/atomicfile/retry_windows.go":                 true, // atomicfile replacement implementation (D5)
	"webview_windows.go":                              true, // WebView2 user data directory migration
}

func TestSmallFilesAreReplacedThroughAtomicfile(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range sources(t) {
		if s.isTest() {
			continue
		}
		ast.Inspect(s.file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Rename" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "os" {
				return true
			}
			seen[s.rel] = true
			if !renameOwners[s.rel] {
				t.Errorf("%s calls os.Rename: write small files with atomicfile.Write or atomicfile.WriteJSON", s.rel)
			}
			return true
		})
	}
	for rel := range renameOwners {
		if !seen[rel] {
			t.Errorf("%s no longer calls os.Rename: remove it from renameOwners", rel)
		}
	}
}
