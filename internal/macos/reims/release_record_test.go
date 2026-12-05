package reims

import "testing"

func TestReleaseRecordRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got := ReadReleaseRecord(dir); got != "" {
		t.Fatalf("empty dir: got %q", got)
	}
	if err := WriteReleaseRecord(dir, ""); err != nil {
		t.Fatal(err)
	}
	if got := ReadReleaseRecord(dir); got != "" {
		t.Fatalf("empty release wrote %q", got)
	}
	if err := WriteReleaseRecord(dir, " 26.7.3\r\n"); err != nil {
		t.Fatal(err)
	}
	if got := ReadReleaseRecord(dir); got != "26.7.3" {
		t.Fatalf("got %q, want 26.7.3", got)
	}
	if err := WriteReleaseRecord("", "tahoe"); err != nil {
		t.Fatalf("no dir should be a no-op, got %v", err)
	}
}
