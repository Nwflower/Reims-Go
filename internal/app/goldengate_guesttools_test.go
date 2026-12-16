package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
)

func TestBuildGuestToolsImageGoldenGateIncludesTweaksAndRegistersBridge(t *testing.T) {
	dataRoot := t.TempDir()
	srv := guesttools.NewTransportServer(nil)
	if _, err := srv.Start(-1); err != nil {
		t.Fatalf("start guesttools server: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	a := &App{cfg: &config.Config{DataRoot: dataRoot}, guestTools: srv}

	vmDir := filepath.Join(dataRoot, "data", "goldengate", "vms", "macos-gg-test")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "goldengate.json"), []byte(`{"active_disk":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := requireGuestToolsVM(vmDir); err != nil {
		t.Fatalf("requireGuestToolsVM rejected goldengate VM dir: %v", err)
	}
	if err := a.buildGuestToolsImage("macos-gg-test", vmDir); err != nil {
		t.Fatalf("buildGuestToolsImage: %v", err)
	}

	raw, err := os.ReadFile(a.guestToolsImagePath("macos-gg-test"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("read REIMSTOOLS image: err=%v len=%d", err, len(raw))
	}
	for _, needle := range []string{"com.reimsgo.guest-tools", "Apply-Golden-Gate-Tweaks.command", "METAL_ERROR_MODE", "pmset -a sleep 0"} {
		if !bytes.Contains(raw, []byte(needle)) {
			t.Fatalf("Golden Gate REIMSTOOLS image missing %q", needle)
		}
	}

	cfg, ok, err := guesttools.ReadVMConfigStrict(vmDir)
	if err != nil || !ok || cfg.DriverID != driver.BuiltinGoldenGateDriverID {
		t.Fatalf("saved Guest Tools config: ok=%v err=%v driverID=%q", ok, err, cfg.DriverID)
	}
	vmKey := driver.NewVMRef(driver.BuiltinGoldenGateDriverID, "macos-gg-test").Key()
	if a.guestTools == nil || !a.guestTools.HasVM(vmKey) {
		t.Fatalf("expected Golden Gate VM %q registered on guestTools bridge", vmKey)
	}
}
