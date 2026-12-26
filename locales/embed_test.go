package locales

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestCompressedCatalogMatchesDisk keeps locales/catalogs.tar.gz in sync with
// the canonical JSON files under locales/{en-US,zh-CN}/. Regenerate with:
//
//	go run ./scripts/i18ngen
func TestCompressedCatalogMatchesDisk(t *testing.T) {
	for _, loc := range []string{"en-US", "zh-CN"} {
		matches, err := filepath.Glob(filepath.Join(loc, "*.json"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("glob %s/*.json: %v", loc, err)
		}
		for _, diskPath := range matches {
			rel := filepath.ToSlash(diskPath)
			want, err := os.ReadFile(diskPath)
			if err != nil {
				t.Fatalf("read %s: %v", diskPath, err)
			}
			got, err := FS.ReadFile(rel)
			if err != nil {
				t.Fatalf("FS.ReadFile(%q): %v (run `go run ./scripts/i18ngen`)", rel, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("locales/catalogs.tar.gz entry %q differs from disk; run `go run ./scripts/i18ngen`", rel)
			}
		}
	}
}
