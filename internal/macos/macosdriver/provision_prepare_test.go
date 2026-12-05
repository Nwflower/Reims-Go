package macosdriver

import (
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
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
	if err := drv.prepareOfflineHelper(cfg, cur, &firstBoot); err != nil {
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
	if !installer.HasProvisionImage(vmDir) {
		t.Fatal("freshly staged REIMSPROV image was prematurely wiped on first start")
	}
	if installer.HasProvisionStagedMarker(vmDir) {
		t.Fatal("one-shot staged marker should be consumed after normal-phase attach")
	}

	// Subsequent normal-phase start wipes the consumed REIMSPROV image.
	var secondBoot plugin.StartIntent
	if err := drv.prepareOfflineHelper(cfg, cur, &secondBoot); err != nil {
		t.Fatalf("prepareOfflineHelper second boot: %v", err)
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
	if err := drv.prepareOfflineHelper(cfg, reims.VMDetail{Name: "restore-prov", Directory: vmDirRestore}, &restoreBoot); err != nil {
		t.Fatalf("prepareOfflineHelper restore boot: %v", err)
	}
	if len(restoreBoot.Args) != 0 || !slices.Contains(restoreBoot.ClearKeys, keyProvisionDisk) {
		t.Fatalf("recovery marker=restore must not re-attach REIMSPROV, got args=%+v clear=%+v", restoreBoot.Args, restoreBoot.ClearKeys)
	}
	if installer.HasProvisionImage(vmDirRestore) {
		t.Fatal("REIMSPROV image must be wiped when recovery marker is restore")
	}
}
