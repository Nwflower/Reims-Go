package reims

import (
	"strings"
	"testing"
)

func TestMergeAndStripProvisionArgs(t *testing.T) {
	base := "-cpu host"
	merged := MergeProvisionArgs(base, `D:\Data\vms\mac\.reims-go-provision.img`)
	if !strings.Contains(merged, "id=reimsprov,") {
		t.Fatalf("expected reimsprov drive arg, got %q", merged)
	}
	merged2 := MergeProvisionArgs(merged, `D:\My VMs\mac,1\.reims-go-provision.img`)
	stripped := StripProvisionArgs(merged2)
	if stripped != base {
		t.Fatalf("StripProvisionArgs = %q, want %q", stripped, base)
	}
	if strings.Contains(stripped, "id=reimsprov,") {
		t.Fatalf("expected reimsprov drive arg removed after strip")
	}
}
