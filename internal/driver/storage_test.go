package driver

import "testing"

func TestValidateSnapshotName(t *testing.T) {
	if got, err := ValidateSnapshotName("  before-ota-26.2 "); err != nil || got != "before-ota-26.2" {
		t.Fatalf("valid name failed: %q %v", got, err)
	}
	if _, err := ValidateSnapshotName("   "); err == nil {
		t.Fatal("expected error for empty snapshot name")
	}
	if _, err := ValidateSnapshotName(`bad"quote`); err == nil {
		t.Fatal("expected error for quote in snapshot name")
	}
}
