package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/version"
)

// Probe the real CreateLinuxVM -> loadLinuxVM -> ListLinuxVMs flow on a scratch
// data root to catch any regression in the VM creation path.
func TestCreateLinuxVMProbe(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{DataRoot: root}
	a := &App{cfg: &cfg, root: dataroot.Open(root, version.Version)}
	// Fake local ISO files for each family.
	isoDir := filepath.Join(root, "iso")
	if err := os.MkdirAll(isoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"win11.iso", "linux.iso", "ios.ipsw", "setup.iso"} {
		if err := os.WriteFile(filepath.Join(isoDir, name), []byte("dummy"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, iso string
	}{
		{"win11", filepath.Join(isoDir, "win11.iso")},
		{"linuxbox", filepath.Join(isoDir, "linux.iso")},
		{"phone", filepath.Join(isoDir, "ios.ipsw")},
	}
	for _, c := range cases {
		t.Logf("CreateLinuxVM(%q, local-iso, %q)", c.name, c.iso)
		if err := a.CreateLinuxVM(c.name, "local-iso", c.iso, 2, 2048, 8); err != nil {
			t.Errorf("CreateLinuxVM(%q) failed: %v", c.name, err)
			continue
		}
		vmDir, conf, err := a.loadLinuxVM(c.name)
		if err != nil {
			t.Errorf("loadLinuxVM(%q) failed: %v", c.name, err)
			continue
		}
		t.Logf("  -> dir=%s family=%q image=%q iso=%q", vmDir, conf.Family, conf.Image, conf.ISO)
	}

	// Explicit family from the per-system page must win over ISO filename
	// guessing, so a local ISO on the Windows page lands in windows/.
	if err := a.CreateLinuxVMForFamily("win-local-iso", "local-iso", filepath.Join(isoDir, "setup.iso"), "windows", 2, 2048, 8); err != nil {
		t.Fatalf("CreateLinuxVMForFamily(windows) failed: %v", err)
	}
	vmDir, conf, err := a.loadLinuxVM("win-local-iso")
	if err != nil {
		t.Fatalf("loadLinuxVM(win-local-iso) failed: %v", err)
	}
	if conf.Family != "windows" || filepath.Base(filepath.Dir(vmDir)) != "windows" {
		t.Errorf("Windows page local ISO landed in dir=%s family=%q", vmDir, conf.Family)
	}
	// Cross-system builtin image must be rejected.
	if err := a.CreateLinuxVMForFamily("cross", "win11-25h2-zh-cn-x64", "", "ios", 2, 2048, 8); err == nil {
		t.Errorf("expected rejection when creating Windows image on iOS page")
	}
	infos := a.ListLinuxVMs()
	for _, info := range infos {
		t.Logf("ListLinuxVMs: name=%s family=%s dir=%s", info.Name, info.GuestFamily, info.Directory)
	}
}
