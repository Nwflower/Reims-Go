package macosdriver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/amdhv"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func TestAMDCPUReachesFinalCommandAndDisableRemovesOnlyOwnedArguments(t *testing.T) {
	const owner = "builtin.guest.macos"
	intent := plugin.StartIntent{PluginID: owner}
	appendAMDIntent(&intent)
	ledger := &plugin.ArgLedger{}
	on := plugin.ReconcileStartIntentsForDriver("-display none", ledger, map[string]bool{owner: true}, owner, []plugin.StartIntent{intent})
	if len(on.Warnings) != 0 || !strings.Contains(on.ExtraArgs, "-cpu "+amdCPU) || len(ledger.Owners[owner]) != 1 {
		t.Fatalf("AMD CPU override lost: %+v; ledger %+v", on, ledger)
	}
	off := plugin.ReconcileStartIntentsForDriver(on.ExtraArgs, ledger, map[string]bool{owner: true}, owner, []plugin.StartIntent{{PluginID: owner, ClearKeys: []string{keyNestedVirt}}})
	if off.ExtraArgs != "-display none" {
		t.Fatalf("disable args: %s", off.ExtraArgs)
	}
	external := plugin.ReconcileStartIntents("", &plugin.ArgLedger{}, map[string]bool{"third.party": true}, []plugin.StartIntent{{PluginID: "third.party", Args: []plugin.ArgFragment{amdFragment("third.party")}}})
	if external.ExtraArgs != "" || len(external.Warnings) == 0 {
		t.Fatal("external plugin gained CPU override")
	}
}

func TestPreparedAMDStartUsesSavedAssetsWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	if err := vmstart.SaveVMNestedVirt(dir, vmstart.VMNestedVirtConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(dir, "opencore.qcow2")
	if err := os.WriteFile(image, []byte("unchanged prepared EFI"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := amdhv.FileSHA256(image)
	if err != nil {
		t.Fatal(err)
	}
	// 缓存数据损坏时必须拒绝启动，不能依靠 EFI 的旧哈希跳过校验。
	if err := writeAMDState(filepath.Join(dir, amdStateFile), amdBootState{ImageSHA256: hash, CPUs: 8}); err != nil {
		t.Fatal(err)
	}
	if err := writeAMDJSON(filepath.Join(dir, amdSourceFile), []byte(`{"tag":"installed","archive_sha256":"invalid"}`)); err != nil {
		t.Fatal(err)
	}
	rep := host.Report{WHPX: "ready", WHPXCaps: host.WHPXCapabilities{NestedVirtProperty: true, KernelIrqchipAvailable: true, NestedSVM: true, NestedNPT: true}}
	d := &ReimsMacOSDriver{}
	in := plugin.StartIntent{PluginID: "builtin.guest.macos"}
	err = d.prepareNestedVirt(context.Background(), config.Config{DataRoot: t.TempDir()}, rt.Installed{}, reims.VMDetail{Directory: dir, CPUs: 8}, "", rep, &in, nil)
	if err == nil || !strings.Contains(err.Error(), "checksum") && !strings.Contains(err.Error(), "digest") {
		t.Fatalf("corrupt installed assets: %v", err)
	}
	if len(in.Args) != 0 {
		t.Fatal("failed preparation still added CPU args")
	}
}
