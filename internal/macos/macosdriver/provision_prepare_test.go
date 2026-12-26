package macosdriver

import (
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestPrepareOfflineHelperProvisionLifecycle(t *testing.T) {
	drv := &ReimsMacOSDriver{opts: Options{OwnerID: "builtin.guest.macos"}}
	cfg := config.Config{}
	buildProv := func(t *testing.T, vmDir string) {
		t.Helper()
		if _, err := installer.BuildProvisionDiskImage(vmDir, installer.ProvisionConfig{
			FullName:    "Test User",
			AccountName: "testuser",
			Password:    "TestPass-2026!",
			Appearance:  "dark",
			SLAAccepted: true,
		}); err != nil {
			t.Fatalf("BuildProvisionDiskImage: %v", err)
		}
	}

	// 1. Freshly staged REIMSPROV on a normal-phase stopped VM (no installer, no recovery
	//    marker) MUST be attached on the first start instead of wiped, and consumes the
	//    one-shot staged marker so a subsequent normal boot wipes it cleanly.
	vmDir := t.TempDir()
	buildProv(t, vmDir)
	cur := reims.VMDetail{Name: "norm-prov", Directory: vmDir, HasInstaller: false}

	var firstBoot plugin.StartIntent
	consumeStaged, err := drv.prepareOfflineHelper(t.Context(), cfg, rt.Installed{}, cur, &firstBoot)
	if err != nil {
		t.Fatalf("prepareOfflineHelper first boot: %v", err)
	}
	hasProvArg := false
	for _, a := range firstBoot.Args {
		if a.Key == keyProvisionDisk {
			hasProvArg = true
		}
	}
	if !hasProvArg {
		t.Fatalf("expected freshly staged REIMSPROV attached on normal-phase start, got args=%+v", firstBoot.Args)
	}
	if !consumeStaged {
		t.Fatal("expected consumeStaged=true for normal-phase start with staged marker")
	}
	if !installer.HasProvisionImage(vmDir) {
		t.Fatal("freshly staged REIMSPROV image was prematurely wiped on first start")
	}
	// Staged marker must stay intact until StartWithCompat succeeds so a failed
	// start does not cause the next boot to wipe the unused REIMSPROV image.
	if !installer.HasProvisionStagedMarker(vmDir) {
		t.Fatal("one-shot staged marker must not be cleared before StartWithCompat succeeds")
	}
	// Simulate StartWithCompat succeeding and consuming the staged marker.
	installer.ClearProvisionStagedMarker(vmDir)

	// Subsequent normal-phase start wipes the consumed REIMSPROV image.
	var secondBoot plugin.StartIntent
	consumeSecond, err := drv.prepareOfflineHelper(t.Context(), cfg, rt.Installed{}, cur, &secondBoot)
	if err != nil {
		t.Fatalf("prepareOfflineHelper second boot: %v", err)
	}
	if consumeSecond {
		t.Fatal("consumeStaged must be false after staged marker was consumed")
	}
	if !slices.Contains(secondBoot.ClearKeys, keyProvisionDisk) {
		t.Fatalf("expected keyProvisionDisk cleared on subsequent normal boot, got %+v", secondBoot)
	}
	if installer.HasProvisionImage(vmDir) {
		t.Fatal("REIMSPROV image should be wiped on subsequent normal boot")
	}

	// 2. When recovery marker is "restore" (exiting recovery after running finishInstall),
	//    prepareOfflineHelper must treat recovery as inactive and wipe REIMSPROV rather
	//    than re-attaching it.
	vmDirRestore := t.TempDir()
	buildProv(t, vmDirRestore)
	installer.ClearProvisionStagedMarker(vmDirRestore)
	startprep.WriteRecoveryMarker(vmDirRestore, "restore")

	var restoreBoot plugin.StartIntent
	consumeRestore, err := drv.prepareOfflineHelper(t.Context(), cfg, rt.Installed{}, reims.VMDetail{Name: "restore-prov", Directory: vmDirRestore}, &restoreBoot)
	if err != nil {
		t.Fatalf("prepareOfflineHelper restore boot: %v", err)
	}
	if consumeRestore || len(restoreBoot.Args) != 0 || !slices.Contains(restoreBoot.ClearKeys, keyProvisionDisk) {
		t.Fatalf("recovery marker=restore must not re-attach REIMSPROV, got consume=%v args=%+v clear=%+v", consumeRestore, restoreBoot.Args, restoreBoot.ClearKeys)
	}
	if installer.HasProvisionImage(vmDirRestore) {
		t.Fatal("REIMSPROV image must be wiped when recovery marker is restore")
	}
}
