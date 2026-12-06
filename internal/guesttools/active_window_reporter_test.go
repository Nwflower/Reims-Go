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

func TestToolsProvisionFilesActiveWindowReporterModeMatchesToolsDisk(t *testing.T) {
	cfg := VMConfig{VMName: "demo", Token: "tok", Port: 12345}
	var diskMode uint16
	for _, f := range ToolsDiskFiles(cfg) {
		if f.Name == "active-window-reporter.js" {
			diskMode = f.Mode
		}
	}
	var provMode uint32
	for _, f := range ToolsProvisionFiles(cfg) {
		if f.Name == "active-window-reporter.js" {
			provMode = f.Mode
		}
	}
	if diskMode == 0 || uint32(diskMode) != provMode || provMode != 0o100755 {
		t.Fatalf("active-window-reporter.js mode mismatch: disk=%#o provision=%#o, want 0100755", diskMode, provMode)
	}
}
