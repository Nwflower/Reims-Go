//go:build windows

package host

import (
	"maps"
	"os"
	"testing"
)

func TestMissingDriverPackages(t *testing.T) {
	candidates := []adapterManifest{
		{"10de:28e0", "nvidia.json"},
		{"10de:28e0", "nvidia.json"},
		{"8086:1234", "intel.json"},
		{"1002:5678", "amd-a.json"},
		{"1002:5678", "amd-b.json"},
		{"1002:5678", "amd-a.json"},
	}
	visible := []VulkanDeviceProbe{{VendorID: 0x8086, DeviceID: 0x1234}}
	got := missingDriverPackages(candidates, visible)
	if !maps.Equal(got, map[string]string{"10de:28e0": "nvidia.json"}) {
		t.Fatalf("expected only the missing unambiguous device, got %v", got)
	}
}

func TestWindowsProcessAffinityAndTopology(t *testing.T) {
	pid := uint32(os.Getpid())
	procMask, sysMask, err := GetProcessAffinityMask(pid)
	if err != nil {
		t.Fatalf("GetProcessAffinityMask(self=%d): %v", pid, err)
	}
	if procMask == 0 || sysMask == 0 {
		t.Fatalf("unexpected zero masks: proc=0x%X sys=0x%X", procMask, sysMask)
	}
	if procMask&sysMask != procMask {
		t.Fatalf("procMask 0x%X is not subset of sysMask 0x%X", procMask, sysMask)
	}

	rep := Inspect(t.TempDir())
	if len(rep.CPUTopology) == 0 {
		t.Fatalf("expected non-empty CPUTopology on Windows")
	}
	if len(rep.GPUs) > 0 {
		for _, g := range rep.GPUs {
			if g.Compat == "" {
				t.Errorf("GPU %q missing Compat grade: %+v", g.Name, g)
			}
			t.Logf("probed GPU: name=%q kind=%s pci=%s:%s drv=%s vk=%s compat=%s (%s %s)",
				g.Name, g.Kind, g.VendorID, g.DeviceID, g.DriverVersion, g.VulkanVersion, g.Compat, g.CompatCode, g.CompatDetail)
		}
	}
	for i, c := range rep.CPUTopology {
		if i > 0 && c.Index <= rep.CPUTopology[i-1].Index {
			t.Fatalf("CPUTopology not strictly sorted at %d: %+v", i, rep.CPUTopology)
		}
		if c.Tier == "" {
			t.Fatalf("empty tier for CPU %d", c.Index)
		}
	}
}

func TestProbeDisplaysNoCallbackLeak(t *testing.T) {
	// Go's Windows syscall callback table holds at most 2000 permanent entries.
	// Exceeding 2000 iterations verifies probeDisplays reuses a single callback slot.
	for i := 0; i < 2100; i++ {
		_ = probeDisplays()
	}
}
