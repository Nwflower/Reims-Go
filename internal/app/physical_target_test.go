package app

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestPhysicalDiskKeepsInstallerDownload(t *testing.T) {
	opts := reims.CreateOpts{SourceMode: "offline", MacOS: "tahoe", Disk: `\\.\PhysicalDrive3`, DiskMode: "in-place"}
	if kind, version := createInstallerTarget(opts); kind != "offline" || version != "tahoe" {
		t.Fatalf("offline target %q %q", kind, version)
	}
	opts.SourceMode = "apple"
	if kind, _ := createInstallerTarget(opts); kind != "online" {
		t.Fatalf("online target %q", kind)
	}
	opts.SourceMode = "disk"
	if kind, _ := createInstallerTarget(opts); kind != "" {
		t.Fatalf("import would download %q", kind)
	}
}
