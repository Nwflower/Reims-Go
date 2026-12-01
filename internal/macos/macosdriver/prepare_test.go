package macosdriver

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestPrepareRecoveryBootSkipsLockedOpenCore(t *testing.T) {
	dir := t.TempDir()
	if err := reims.WriteCustomOpenCoreMeta(dir, reims.CustomOpenCoreMeta{LockedOpenCore: true}); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"want", "restore"} {
		startprep.WriteRecoveryMarker(dir, marker)
		var log bytes.Buffer
		d := &ReimsMacOSDriver{}
		if err := d.prepareRecoveryBoot(t.Context(), nil, "locked", dir, &log); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log.String(), "Skipping recovery boot picker") || startprep.ReadRecoveryMarker(dir) != marker {
			t.Fatalf("locked OpenCore recovery marker %q was not skipped", marker)
		}
	}
}

func argKeys(in plugin.StartIntent) []string {
	keys := make([]string, 0, len(in.Args))
	for _, arg := range in.Args {
		keys = append(keys, arg.Key)
	}
	return keys
}

func TestDirectStartKeepsGuestToolsAndClearsDesktopReboot(t *testing.T) {
	const owner = "builtin.guest.macos"
	cfg := config.Config{DataRoot: t.TempDir()}
	rep := host.Report{NeedsColdRebootWorkaround: true}
	root := cfg.DataRoot
	tools := reims.MergeGuestToolsArgs("-cpu host", "tools.img")
	attached := qmp.MergeWin10RebootUnixArgs(tools, qmp.RebootSocketPath(root, cfg.TempDir(), "mac"))
	d := &ReimsMacOSDriver{opts: Options{OwnerID: owner}}
	intent := plugin.StartIntent{PluginID: owner}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &intent); err != nil {
		t.Fatal(err)
	}
	if len(intent.PostStart) != 0 || !slices.Contains(intent.ClearKeys, keyWin10ColdReboot) {
		t.Fatalf("direct start cold-reboot intent = %+v", intent)
	}
	for _, enabled := range []bool{true, false} {
		active := map[string]bool{owner: true, builtin.IDGuestTools: enabled}
		base := startBaseArgs(attached, false, active)
		out := plugin.ReconcileStartIntentsForDriver(base, &plugin.ArgLedger{}, active, owner, []plugin.StartIntent{intent})
		if strings.Contains(out.ExtraArgs, "-no-reboot") || !strings.Contains(out.ExtraArgs, "-cpu host") ||
			reims.HasGuestToolsArgs(out.ExtraArgs) != enabled {
			t.Fatalf("Guest Tools enabled=%v: unexpected launch args %q", enabled, out.ExtraArgs)
		}
	}
}

func TestPrepareWorkaroundsHonourSettingsAndRuntime(t *testing.T) {
	whpx, cold := true, true
	d := &ReimsMacOSDriver{opts: Options{OwnerID: "test.macos", ManagedByDesktop: true,
		WHPXFallbackEnabled: func() bool { return whpx }, ColdRebootEnabled: func() bool { return cold }}}
	rep := host.Report{WHPXCaps: host.WHPXCapabilities{KernelIrqchipAvailable: true, NestedVirtProperty: false}}
	var in plugin.StartIntent
	d.prepareWHPXFallback(config.Config{}, rt.Installed{}, reims.VMDetail{}, rep, &in)
	if !slices.Equal(argKeys(in), []string{keyKernelIrqchip}) {
		t.Fatalf("WHPX args = %+v", in.Args)
	}
	for _, key := range []string{keyOfflineHelper, keyWin10ColdReboot} {
		in.ClearKeys = append(in.ClearKeys, key)
	}
	in = plugin.StartIntent{}
	d.prepareWHPXFallback(config.Config{}, rt.Installed{Manifest: rt.Manifest{Capabilities: []string{"nested-virt-nonfatal"}}}, reims.VMDetail{}, rep, &in)
	if len(in.Args) != 0 || !slices.Contains(in.ClearKeys, keyKernelIrqchip) {
		t.Fatalf("capable runtime = %+v", in)
	}
	whpx = false
	in = plugin.StartIntent{}
	d.prepareWHPXFallback(config.Config{}, rt.Installed{}, reims.VMDetail{}, rep, &in)
	if len(in.Args) != 0 {
		t.Fatalf("disabled WHPX fallback = %+v", in)
	}

	rep.NeedsColdRebootWorkaround = true
	root := t.TempDir()
	cfg := config.Config{DataRoot: root}
	in = plugin.StartIntent{}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &in); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(argKeys(in), keyWin10ColdReboot) || len(in.PostStart) != 1 {
		t.Fatalf("cold reboot = %+v", in)
	}
	cold = false
	in = plugin.StartIntent{}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Args) != 0 || len(in.PostStart) != 0 {
		t.Fatalf("disabled cold reboot = %+v", in)
	}
}
