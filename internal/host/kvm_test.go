package host

import "testing"

func TestClassifyKVM(t *testing.T) {
	if got := ClassifyKVM("arm64", true, true, false, true); got != KVMUnsupported {
		t.Fatalf("arm64 = %s", got)
	}
	if got := ClassifyKVM("amd64", true, true, false, true); got != KVMReady {
		t.Fatalf("ready = %s", got)
	}
	if got := ClassifyKVM("amd64", true, true, true, false); got != KVMPermission {
		t.Fatalf("permission = %s", got)
	}
	if got := ClassifyKVM("amd64", true, false, false, false); got != KVMMissing {
		t.Fatalf("missing = %s", got)
	}
	if got := ClassifyKVM("amd64", false, false, false, false); got != KVMNoVirt {
		t.Fatalf("no virt = %s", got)
	}
	if got := ClassifyKVM("amd64", false, true, false, false); got != KVMNoVirt {
		t.Fatalf("device present but CPU virt off = %s", got)
	}
}
