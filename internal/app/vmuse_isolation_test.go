package app

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func enableVMUseTracing(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	t.Cleanup(func() { vmuse.Default.SetEnabled(prev) })
}

func vmUseSummary(t *testing.T, handlers map[string]plugin.RPCRequestHandler) pluginproto.VMUseSummary {
	t.Helper()
	result, err := handlers["host/vmuse.diagnostics"](t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.(pluginproto.VMUseDiagnostics).RecentSummary
}

func TestVMUseCallerIsolation(t *testing.T) {
	enableVMUseTracing(t)
	ct := newConsoleTestApp(t)
	a := ct.app
	mgr, err := plugin.NewManager(plugin.ManagerOptions{Secrets: testSecretStore(), DataRoot: t.TempDir(), HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	a.pluginMgr = mgr
	const reader, writer = "test.vmuse.reader", "test.vmuse.writer"
	for _, id := range []string{reader, writer} {
		err := mgr.Registry().Register(plugin.PluginDef{
			Manifest: plugin.Manifest{ID: id, Version: "1.0.0", Name: plugin.LocalizedText{EnUS: id}, Permissions: []string{"vm:read", "vm:screen", "qmp:write"},
				Settings: &plugin.SettingsSchema{Scope: "vm", Properties: map[string]plugin.SettingProperty{"login_password": {Type: "string", Secret: true}}}},
			Source: plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true,
			Activate: func(context.Context, *plugin.Scope) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		a.grantEphemeralVMAccess(id, ct.ref.Key())
	}
	mgr.Registry().Reconcile(t.Context())
	if err := mgr.SetSettings(writer, ct.ref.Key(), map[string]any{"login_password": "private-input-fixture"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ready := make(chan struct{})
	calls := map[string]string{reader: "host/console.screenshot", writer: "host/console.typeSecret"}
	for id, method := range calls {
		handler := a.hostAPISvc().Handlers(mgr, id)[method]
		params := map[string]string{"vm": ct.ref.Key()}
		if id == writer {
			params["setting"] = "login_password"
		}
		raw, _ := json.Marshal(params)
		wg.Go(func() {
			<-ready
			if _, err := handler(t.Context(), raw); err != nil {
				t.Errorf("%s: %v", method, err)
			}
		})
	}
	close(ready)
	wg.Wait()
	for id, method := range calls {
		got := vmUseSummary(t, a.hostAPISvc().Handlers(mgr, id))
		if got.Total.Samples != 1 || got.Failures != 0 || len(got.Methods) != 1 || got.Methods[method].Samples != 1 {
			t.Errorf("unexpected %s summary: %+v", id, got)
		}
		if _, ok := got.Stages["thumb.encode"]; ok != (id == reader) {
			t.Errorf("image stage crossed plugin boundary: %+v", got)
		}
	}
	blob, _ := json.Marshal(vmuse.Default.Recent(2))
	for _, s := range []string{reader, writer, "private-input-fixture", "login_password", "recorded_at"} {
		if strings.Contains(string(blob), s) {
			t.Fatal("private data in export")
		}
	}
}

func TestVMUseDataRootFence(t *testing.T) {
	enableVMUseTracing(t)
	a, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read"}})
	svc := a.hostAPISvc()
	old := svc.Handlers(mgr, hostContractPlugin)
	caller := vmHost{svc, svc.traceRoot, mgr, hostContractPlugin}
	call := caller.hostVMMethod("host/vm.get", func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error) { return nil, nil })
	if _, err := call(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got := vmUseSummary(t, old); got.Total.Samples != 1 {
		t.Fatal(got)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	pending := caller.hostVMMethod("host/vm.get", func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error) {
		close(entered)
		<-release
		return nil, nil
	})
	done := make(chan error, 1)
	go func() { _, err := pending(t.Context(), nil); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("handler did not start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("handler timed out")
	}
	a.mu.Lock()
	advanceDataRootLocked(a, true)
	a.mu.Unlock()
	next := svc.Handlers(mgr, hostContractPlugin)
	before, err := next["host/vmuse.diagnostics"](t.Context(), nil)
	close(release)
	if err != nil || before.(pluginproto.VMUseDiagnostics).RecentSummary.Total.Samples != 0 {
		t.Errorf("old sample visible: %+v %v", before, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := vmUseSummary(t, next); got.Total.Samples != 0 {
		t.Fatalf("late sample visible: %+v", got)
	}
	if got := vmUseSummary(t, old); got.Total.Samples != 0 {
		t.Fatalf("stale handler visible: %+v", got)
	}
	fresh := vmHost{svc, svc.traceRoot, mgr, hostContractPlugin}
	call = fresh.hostVMMethod("host/vm.get", func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error) { return nil, nil })
	if _, err := call(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if vmUseSummary(t, next).Total.Samples != 1 || vmUseSummary(t, old).Total.Samples != 0 {
		t.Fatal("old manager inherited new scope")
	}
}

func TestVMUseHostPanic(t *testing.T) {
	enableVMUseTracing(t)
	a, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read"}})
	svc := a.hostAPISvc()
	handlers := svc.Handlers(mgr, hostContractPlugin)
	h := vmHost{svc, svc.traceRoot, mgr, hostContractPlugin}
	const secret = "private panic text"
	call := h.hostVMMethod("host/vm.get", func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error) { panic(secret) })
	defer func() {
		if recover() != secret {
			t.Fatal("panic did not propagate")
		}
		recent := vmuse.Default.Recent(1)
		if len(recent) != 1 || recent[0].OK || recent[0].ErrorCode != "panic" || vmUseSummary(t, handlers).Failures != 1 {
			t.Fatal(recent)
		}
		if _, ok := recent[0].StagesUS["host.total"]; !ok {
			t.Fatal("missing total")
		}
		blob, _ := json.Marshal(recent)
		if strings.Contains(string(blob), secret) {
			t.Fatal("panic value leaked")
		}
	}()
	_, _ = call(t.Context(), nil)
}

func TestVMUseSessionEndAndDeleteHash(t *testing.T) {
	enableVMUseTracing(t)
	ct := newConsoleTestApp(t)
	a := ct.app
	_, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read", "vm:control"}})
	a.pluginMgr = mgr
	handlers := a.hostAPISvc().Handlers(mgr, hostContractPlugin)
	vm, err := a.resolveVMInfo(ct.drv.ID(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	a.beginAgentSession(mgr, hostContractPlugin, vm, "", "", "auto", false)
	raw, _ := json.Marshal(pluginproto.VMParams{VM: ct.ref.Key()})
	// An existing owner can end the session without qmp:write.
	if _, err := handlers["host/session.end"](t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if a.hasActiveAgentSession(ct.ref.Key()) {
		t.Fatal("session still active")
	}
	end := vmuse.Default.Recent(1)[0]
	if !end.OK || end.VMHash == "" || end.Method != "host/session.end" {
		t.Fatal(end)
	}
	if got := vmUseSummary(t, handlers).Methods["host/session.end"].Stages; got["host.resolve_vm"].Calls != 2 || got["host.broker_audit"].Calls != 1 || got["host.total"].Calls != 1 {
		t.Fatal(got)
	}
	if _, err := handlers["host/vm.delete"](t.Context(), raw); err == nil {
		t.Fatal("unowned VM deletion was accepted")
	}
	del := vmuse.Default.Recent(1)[0]
	if del.Method != "host/vm.delete" || del.ErrorCode != "not_authorized" || del.VMHash != end.VMHash {
		t.Fatal(del)
	}
	// Lists have no single VM. Diagnostics is a read-only probe and emits no record.
	if _, err := handlers["host/vm.list"](t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	list := vmuse.Default.Recent(1)[0]
	_ = vmUseSummary(t, handlers)
	if list.Method != "host/vm.list" || list.VMHash != "" || vmuse.Default.Recent(1)[0].TraceID != list.TraceID {
		t.Fatal(list)
	}
}

func TestVMUseHandshake(t *testing.T) {
	if os.Getenv("REIMS_TEST_VMUSE_HANDSHAKE") == "1" {
		sdk := pluginsdk.New()
		sdk.Handle("test/features", func(ctx context.Context, _ json.RawMessage) (any, error) {
			if sdk.HasFeature("host.vmuse.diagnostics") {
				if _, err := sdk.VMUseDiagnostics(ctx); err != nil {
					return nil, err
				}
			}
			return sdk.InitInfo().Features, nil
		})
		if err := sdk.Serve(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_VMUSE_HANDSHAKE", "1")
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	for _, desktop := range []bool{false, true} {
		opts := plugin.SidecarOptions{PluginID: hostContractPlugin, ExePath: exe, Args: []string{"-test.run=^TestVMUseHandshake$", "-test.timeout=20s"}, DataDir: t.TempDir()}
		if desktop {
			a, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: []string{"vm:read"}})
			opts.ExtraHandlers = a.hostAPISvc().Handlers(mgr, hostContractPlugin)
		}
		sup := plugin.NewSidecarSupervisor(opts)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		var features []string
		err := sup.Call(ctx, "test/features", nil, &features)
		cancel()
		sup.Stop()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(features, "host.audit") {
			t.Fatal("supervisor method missing")
		}
		for _, name := range []string{"host.vmuse.diagnostics", "host.vm.get", "host.session", "host.console.screenshot.region"} {
			if slices.Contains(features, name) != desktop {
				t.Errorf("desktop=%t: unexpected %s", desktop, name)
			}
		}
	}
}
