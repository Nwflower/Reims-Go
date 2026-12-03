package reims

import "testing"

func TestMergeAndStripProvisionArgs(t *testing.T) {
	base := "-cpu host"
	merged := MergeProvisionArgs(base, `D:\Data\vms\mac\.reims-go-provision.img`)
	if !HasProvisionArgs(merged) {
		t.Fatalf("expected HasProvisionArgs=true, got %q", merged)
	}
	merged2 := MergeProvisionArgs(merged, `D:\My VMs\mac,1\.reims-go-provision.img`)
	stripped := StripProvisionArgs(merged2)
	if stripped != base {
		t.Fatalf("StripProvisionArgs = %q, want %q", stripped, base)
	}
	if HasProvisionArgs(stripped) {
		t.Fatalf("expected HasProvisionArgs=false after strip")
	}
}
