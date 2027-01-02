package arm64driver

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
)

func TestCreateMemoryDefaultsToHostAndKeepsExplicitValue(t *testing.T) {
	p, issues := profileFromCreateOptions("auto", nil)
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	if p.MemoryMiB < 4096 || p.MemoryMiB > 16384 || p.MemoryMiB%1024 != 0 {
		t.Fatalf("default memory = %d MiB, host default = %v GB", p.MemoryMiB, host.DefaultMemoryGB())
	}
	p, issues = profileFromCreateOptions("fixed", map[string]any{"memory": "24G"})
	if len(issues) > 0 || p.MemoryMiB != 24576 {
		t.Fatalf("explicit memory = %d MiB, issues %v", p.MemoryMiB, issues)
	}
}
