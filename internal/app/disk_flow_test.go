package app

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestGetDefenderExclusionCommand(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: `D:\Rei's VMs`}}
	want := `Add-MpPreference -ExclusionPath 'D:\Rei''s VMs' -ExclusionProcess 'qemu-system-x86_64.exe'`
	if !host.Platform().Defender {
		want = ""
	}
	if got := a.GetDefenderExclusionCommand(); got != want {
		t.Fatalf("GetDefenderExclusionCommand = %q, want %q", got, want)
	}
}

func TestVMStatsDiskHeaderMeta(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	disk := filepath.Join(cfg.DataRoot, "disk.qcow2")
	hdr := make([]byte, 104)
	copy(hdr, "QFI\xfb")
	binary.BigEndian.PutUint32(hdr[4:8], 3)
	binary.BigEndian.PutUint32(hdr[60:64], 2)
	binary.BigEndian.PutUint64(hdr[72:80], 0x10)
	if err := os.WriteFile(disk, hdr, 0o644); err != nil {
		t.Fatal(err)
	}

	drv := &appSecondDriver{
		id: driver.BuiltinReimsMacOSDriverID,
		vms: []driver.VMInfo{{
			Name:      "test",
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Directory: cfg.DataRoot,
			State:     "stopped",
			DiskPath:  disk,
		}},
	}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.macos", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.id, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	a := &App{
		cfg:          cfg,
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
		vm:           vmInventoryController{lastVMsAt: time.Now()},
	}
	stats, err := a.GetVMStats("", "test")
	if err != nil || !stats.DiskExtendedL2 || stats.DiskSnapshotCount != 2 {
		t.Fatalf("GetVMStats = %+v, %v", stats, err)
	}
}
