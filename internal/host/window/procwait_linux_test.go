package window

import (
	"os"
	"testing"
)

func TestParseProcStartTime(t *testing.T) {
	stat := "1234 (sleep helper) S 1 1234 1234 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 987654 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	got, ok := parseProcStartTime(stat)
	if !ok || got != 987654 {
		t.Fatalf("parseProcStartTime = %d, %v", got, ok)
	}
	self, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := parseProcStartTime(string(self)); !ok {
		t.Fatal("failed to parse /proc/self/stat")
	}
}
