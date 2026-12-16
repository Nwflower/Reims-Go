package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
)

func TestAppleNativeCLIUsesItsOwnDriverWithoutWindowsRuntime(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	cfg := &config.Config{DataRoot: root}
	mgr, router, err := openCLIPluginManager(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	wantApple := runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"
	if isAppleCreateDriver(defaultCreateDriver()) != wantApple {
		t.Fatalf("unexpected default %q on %s/%s", defaultCreateDriver(), runtime.GOOS, runtime.GOARCH)
	}
	if !wantApple {
		return
	}
	if len(mgr.Registry().AutoInstallers()) != 0 {
		t.Fatal("Apple VZ must not register the vGPU auto-installer")
	}
	apple, err := router.DriverByID(defaultCreateDriver())
	if err != nil {
		t.Fatal(err)
	}
	if apple.RuntimeKind() != "external" || !driver.HasCapability(apple.Capabilities(), driver.CapWindow) {
		t.Fatalf("unexpected native driver metadata: %v", apple)
	}
	if _, err := router.DriverByID(driver.BuiltinReimsMacOSDriverID); err == nil {
		t.Fatal("the Apple host must not load the Windows runtime driver")
	}
	registry := filepath.Join(cfg.XDGConfigDir(), "reims-ctl", "vms.toml")
	if err := os.MkdirAll(filepath.Dir(registry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, []byte("[[vm]]\nname = \"legacy\"\ndir = \"/not-used\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	vms, err := router.ListAllVMs(t.Context())
	if err != nil || len(vms) != 1 || !vms[0].DriverUnavailable || vms[0].DriverID != driver.BuiltinReimsMacOSDriverID {
		t.Fatalf("legacy entries should be listed without loading the Windows runtime: %+v, %v", vms, err)
	}
	err = vmCreate(t.Context(), cfg, "en-US", []string{"--gpu", "auto", "mac"}, false)
	if err == nil || !strings.Contains(err.Error(), "--gpu") {
		t.Fatalf("native create silently accepted a Windows graphics option: %v", err)
	}
}
