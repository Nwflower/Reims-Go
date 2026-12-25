package privsock

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestChooseSocketPathEmptyAndFallback(t *testing.T) {
	if got := ChooseSocketPath(nil); got != "" {
		t.Fatalf("ChooseSocketPath(nil) = %q, want empty", got)
	}
	cand := filepath.Join(t.TempDir(), "bridge.sock")
	if got := ChooseSocketPath([]string{"", cand}); got != cand {
		t.Fatalf("ChooseSocketPath = %q, want %q", got, cand)
	}
}

func TestControlSocketPathFormat(t *testing.T) {
	got := ControlSocketPath("0123456789abcdef", "fedcba9876543210")
	base := filepath.Base(got)
	if !strings.HasPrefix(base, "control-0123456789abcdef-fedcba9876543210") || !strings.HasSuffix(base, ".sock") {
		t.Fatalf("ControlSocketPath = %q", got)
	}
}

func TestVMSocketPathLengthGuard(t *testing.T) {
	base := t.TempDir()
	shortDir := filepath.Join(base, "mac")
	if len(filepath.Join(shortDir, "bridge.sock")) <= maxVMSocketPathLen {
		if got := VMSocketPath(shortDir, base, "mac", "bridge.sock"); got != filepath.Join(shortDir, "bridge.sock") {
			t.Fatalf("short path = %q", got)
		}
	}
	longDir := filepath.Join(base, strings.Repeat("a", 50), strings.Repeat("b", 60))
	tmpDir := filepath.Join(base, "t")
	got := VMSocketPath(longDir, tmpDir, "mac", "bridge.sock")
	if len(got) > maxVMSocketPathLen {
		t.Fatalf("fallback tmpDir path = %q (len %d > %d)", got, len(got), maxVMSocketPathLen)
	}
	if len(filepath.Join(tmpDir, "rg-000000000000.sock")) <= maxVMSocketPathLen && !strings.HasPrefix(got, tmpDir) {
		t.Fatalf("fallback tmpDir path = %q, want prefix %q", got, tmpDir)
	}
	// Even when tmpDir itself exceeds the limit, the chosen path stays bounded.
	got2 := VMSocketPath(longDir, longDir, "mac", "bridge.sock")
	if len(got2) > maxVMSocketPathLen {
		t.Fatalf("double-long fallback path = %q (len %d > %d)", got2, len(got2), maxVMSocketPathLen)
	}
}
