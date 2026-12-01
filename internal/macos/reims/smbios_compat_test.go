package reims

import (
	"os"
	"testing"
)

func TestBuildSMBIOSType17Value(t *testing.T) {
	if got := BuildSMBIOSType17Value(6400, 34, true); got != "type=17,speed=6400,memory_type=34" {
		t.Fatalf("with memory_type: got %q", got)
	}
	if got := BuildSMBIOSType17Value(6400, 34, false); got != "type=17,speed=6400" {
		t.Fatalf("without memory_type: got %q", got)
	}
	if got := BuildSMBIOSType17Value(3200, 0, true); got != "type=17,speed=3200" {
		t.Fatalf("zero memory_type: got %q", got)
	}
	if got := BuildSMBIOSType17Value(0, 34, true); got != "" {
		t.Fatalf("zero speed: got %q", got)
	}
	if got := BuildSMBIOSType17Value(70000, 34, true); got != "" {
		t.Fatalf("overflow speed: got %q", got)
	}
}

func TestHasAndMergeSMBIOSType17Arg(t *testing.T) {
	if HasSMBIOSType17Arg("-machine kernel-irqchip=off") {
		t.Fatal("unexpected true for unrelated args")
	}
	if !HasSMBIOSType17Arg("-smbios type=17,speed=6400,memory_type=34") {
		t.Fatal("expected true for -smbios type=17")
	}
	if !HasSMBIOSType17Arg("-smbios=type=17,speed=3200") {
		t.Fatal("expected true for -smbios=type=17")
	}
	if HasSMBIOSType17Arg("-smbios type=2") {
		t.Fatal("unexpected true for type=2")
	}

	merged := MergeSMBIOSType17Args("-machine kernel-irqchip=off", 6400, 34, true)
	if merged != "-machine kernel-irqchip=off -smbios type=17,speed=6400,memory_type=34" {
		t.Fatalf("merged = %q", merged)
	}
	// Existing manual type=17 must not be duplicated.
	keep := MergeSMBIOSType17Args("-smbios type=17,speed=5200", 6400, 34, true)
	if keep != "-smbios type=17,speed=5200" {
		t.Fatalf("existing type=17 altered: %q", keep)
	}
}

func TestProbeQEMUSupportsSMBIOSMemoryTypeMissingBinary(t *testing.T) {
	if ProbeQEMUSupportsSMBIOSMemoryType("", nil) {
		t.Fatal("empty path should return false")
	}
	if ProbeQEMUSupportsSMBIOSMemoryType("nonexistent-qemu-binary-12345", nil) {
		t.Fatal("missing binary should return false")
	}
	exe, err := os.Executable()
	if err == nil && ProbeQEMUSupportsSMBIOSMemoryType(exe, nil) {
		t.Fatal("test binary should refuse -smbios and return false")
	}
}
