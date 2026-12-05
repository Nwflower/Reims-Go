package guesttools

import (
	"os/exec"
	"testing"
)

func TestActiveWindowReporterBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is unavailable")
	}
	cmd := exec.Command(node, "testdata/active_window_reporter.cjs", "active_window_reporter.js")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("window reporter: %v\n%s", err, output)
	}
}
