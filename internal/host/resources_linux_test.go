//go:build linux

package host

import (
	"runtime"
	"strings"
	"testing"
)

func TestParseLinuxMeminfo(t *testing.T) {
	total, avail, ok := parseLinuxMeminfo(strings.NewReader("MemTotal:       16384000 kB\nMemFree: 100 kB\nMemAvailable:    8192000 kB\n"))
	if !ok || total != 16384000 || avail != 8192000 {
		t.Fatalf("meminfo = %d %d %v", total, avail, ok)
	}
}

func TestParseLinuxPhysicalCores(t *testing.T) {
	cpuinfo := `processor	: 0
physical id	: 0
core id		: 0

processor	: 1
physical id	: 0
core id		: 0

processor	: 2
physical id	: 0
core id		: 1
`
	if got := parseLinuxPhysicalCores(strings.NewReader(cpuinfo)); got != 2 {
		t.Fatalf("physical cores = %d", got)
	}
}

func TestLinuxInspectFillsHardwareFacts(t *testing.T) {
	rep := Inspect(t.TempDir())
	if rep.LogicalCPUs <= 0 || rep.PhysicalCores <= 0 {
		t.Fatalf("CPU counts = %dC / %dT", rep.PhysicalCores, rep.LogicalCPUs)
	}
	if rep.TotalRAMGB <= 0 {
		t.Fatalf("TotalRAMGB = %g", rep.TotalRAMGB)
	}
	if rep.FreeDiskGB <= 0 {
		t.Fatalf("FreeDiskGB = %g", rep.FreeDiskGB)
	}
	if runtime.GOARCH == "amd64" {
		if rep.Capabilities.Provider != ProviderKVM {
			t.Fatalf("provider = %s", rep.Capabilities.Provider)
		}
		switch rep.KVM {
		case KVMReady, KVMMissing, KVMPermission, KVMNoVirt:
		default:
			t.Fatalf("KVM = %s", rep.KVM)
		}
	}
}
