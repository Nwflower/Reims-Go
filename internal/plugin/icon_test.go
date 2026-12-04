package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePluginIcon(t *testing.T) {
	validSVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="8"/></svg>`

	if err := ValidatePluginIcon(nil, false); err != nil {
		t.Fatalf("nil icon should be valid: %v", err)
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "sky", SVG: "assets/icon.svg"}, false); err != nil {
		t.Fatalf("external icon path should be valid: %v", err)
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "indigo", SVG: validSVG}, true); err != nil {
		t.Fatalf("builtin inline svg should be valid: %v", err)
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "magenta"}, false); err == nil {
		t.Fatal("expected invalid tone error")
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "sky", SVG: validSVG}, false); err == nil {
		t.Fatal("expected external inline svg error")
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "sky", SVG: "icon.png"}, false); err == nil {
		t.Fatal("expected non-svg extension error")
	}
	if err := ValidatePluginIcon(&PluginIcon{Tone: "sky", SVG: `<svg><script>alert(1)</script></svg>`}, true); err == nil {
		t.Fatal("expected active svg content error")
	}
}

func TestResolvePluginIconFromPackageDir(t *testing.T) {
	dir := t.TempDir()
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="4" y="4" width="16" height="16"/></svg>`
	if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(svg), 0o644); err != nil {
		t.Fatal(err)
	}

	got := ResolvePluginIcon(&PluginIcon{Tone: "TEAL", SVG: "icon.svg"}, dir, false)
	if got == nil {
		t.Fatal("expected resolved icon")
	}
	if got.Tone != "teal" {
		t.Fatalf("tone = %q, want teal", got.Tone)
	}
	if !strings.HasPrefix(got.SVG, "<svg") || !strings.Contains(got.SVG, "<rect") {
		t.Fatalf("unexpected resolved svg: %q", got.SVG)
	}
}
