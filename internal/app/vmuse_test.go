package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/version"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func TestVMUseHostStages(t *testing.T) {
	ct := newConsoleTestApp(t)
	_, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read", "vm:screen", "qmp:write"}, Engines: plugin.Engines{PluginAPI: "^1.3.0"}})
	a := ct.app
	a.pluginMgr = mgr
	a.grantEphemeralVMAccess(hostContractPlugin, ct.ref.Key())
	handlers := a.hostAPISvc().Handlers(mgr, hostContractPlugin)
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)

	for _, tc := range []struct {
		method string
		params any
		extra  []string
	}{
		{"host/vm.get", pluginproto.VMParams{VM: ct.ref.Key()}, nil},
		{"host/console.screenshot", pluginproto.ScreenshotParams{VM: ct.ref.Key(), Format: "png", MaxEdge: new(80), Region: &pluginproto.Region{Width: 128, Height: 100}}, []string{"host.snapshot", "thumb.size", "thumb.decode_scale", "thumb.encode", "host.base64"}},
		{"host/console.pointer", pluginproto.PointerParams{VM: ct.ref.Key(), Action: "move", X: 1, Y: 2, Width: 20, Height: 30}, []string{"host.snapshot"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			raw, err := json.Marshal(tc.params)
			if err != nil {
				t.Fatal(err)
			}
			before := vmuse.Default.Summary().Methods[tc.method].Stages["host.resolve_vm"]
			out, err := handlers[tc.method](t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			recent := vmuse.Default.Recent(1)
			if len(recent) != 1 || recent[0].Method != tc.method || !recent[0].OK || recent[0].VMHash == "" {
				t.Fatalf("missing trace: %+v", recent)
			}
			record := recent[0]
			for _, stage := range append(tc.extra, "host.auth", "host.resolve_vm", "host.broker_audit", "host.total") {
				if _, ok := record.StagesUS[stage]; !ok {
					t.Errorf("missing %s in %+v", stage, record)
				}
			}
			if tc.method == "host/vm.get" {
				after := vmuse.Default.Summary().Methods[tc.method].Stages["host.resolve_vm"]
				if after.Calls-before.Calls != 1 || after.Samples-before.Samples != 1 {
					t.Errorf("VM and SSH user lookups: before=%+v after=%+v", before, after)
				}
			}
			if tc.method == "host/console.screenshot" {
				shot := out.(pluginproto.ScreenshotResult)
				data, err := base64.StdEncoding.DecodeString(shot.Data)
				if err != nil || len(data) == 0 || record.PayloadBytes != len(data) || record.OutputWidth != shot.Width || record.OutputHeight != shot.Height || record.SourceWidth != shot.SourceWidth || record.SourceHeight != shot.SourceHeight {
					t.Fatalf("bad image metadata: %+v", record)
				}
				blob, _ := json.Marshal(record)
				if strings.Contains(string(blob), shot.Data) || strings.Contains(string(blob), ct.ref.Key()) {
					t.Fatal("trace exposed frame or VM")
				}
			}
		})
	}
	result, err := handlers["host/vmuse.diagnostics"](t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := result.(pluginproto.VMUseDiagnostics)
	if !d.TraceEnabled || d.RecentSummary.Methods["host/vm.get"].Samples < 1 || d.RecentSummary.Stages["thumb.encode"].Samples < 1 {
		t.Fatal(d)
	}
}

func TestVMUseDiagnosticsContract(t *testing.T) {
	a, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read"}, Engines: plugin.Engines{PluginAPI: "^1.3.0"}})
	a.controlGen = 42
	handler := a.hostAPISvc().Handlers(mgr, hostContractPlugin)["host/vmuse.diagnostics"]
	var rpcErr *plugin.RPCError
	if _, err := handler(t.Context(), json.RawMessage(`{"unknown":1}`)); !errors.As(err, &rpcErr) || rpcErr.Code != plugin.RPCInvalidParams {
		t.Fatalf("expected strict params, got %v", err)
	}
	check := func(active bool) {
		t.Helper()
		result, err := handler(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		d := result.(pluginproto.VMUseDiagnostics)
		want := []string{"screenshot_jpeg", "screenshot_png", "screenshot_region_max_edge", "console_held_release", "vmuse_trace_v1", "vmuse_diagnostics_v1", "console_batch_v1", "screenshot_diff_v1", "host_cancel_v1"}
		if d.HostVersion != version.Version || d.PluginAPIVersion != plugin.PluginAPIVersion || d.ProtocolVersion != 1 || d.ControlGen != 42 || d.GuestToolsBridgeActive != active || d.TraceEnabled != vmuse.Default.Enabled() || !slices.Equal(d.Capabilities, want) {
			t.Fatalf("diagnostics: %+v", d)
		}
	}
	check(false)
	if a.guestTools != nil {
		t.Fatal("diagnostics created a bridge")
	}
	srv := guesttools.NewTransportServer(nil)
	a.guestTools = srv
	check(false)
	if _, err := srv.Start(-1); err != nil {
		t.Fatal(err)
	}
	defer closeGuestTools(srv)
	check(true)
	closeGuestTools(srv)
	check(false)
	if err := mgr.Registry().SetDesired(t.Context(), hostContractPlugin, false); err != nil {
		t.Fatal(err)
	}
	if _, err := handler(t.Context(), nil); err == nil {
		t.Fatal("inactive plugin was accepted")
	}
	other, unprivileged := newHostContractEnv(t, plugin.Manifest{})
	if _, err := other.hostAPISvc().Handlers(unprivileged, hostContractPlugin)["host/vmuse.diagnostics"](t.Context(), nil); err == nil {
		t.Fatal("missing vm:read was accepted")
	}
}
