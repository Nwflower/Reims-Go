package app

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func float64Ptr(value float64) *float64 { return &value }

func newPanelBridgeTestApp(t *testing.T, permissions ...string) *App {
	t.Helper()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{Secrets: testSecretStore(), DataRoot: t.TempDir(), HostVersion: "0.2.12"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	def := plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema: 1, ID: "vendor.panel", Version: "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "Test panel"},
			Permissions: permissions,
			Settings: &plugin.SettingsSchema{Scope: "both", Properties: map[string]plugin.SettingProperty{
				"enabled":                {Type: "boolean", Default: true},
				"count":                  {Type: "integer", Minimum: float64Ptr(0), Maximum: float64Ptr(10)},
				"mode":                   {Type: "string", Enum: []string{"dev", "prod"}, Default: "dev"},
				"secret":                 {Type: "string", Secret: true},
				"vm_only":                {Type: "boolean", Scope: "vm"},
				"required":               {Type: "string", Required: true},
				computerUseAccessSetting: {Type: "boolean"},
			}},
			Contributes: plugin.Contributes{
				Panels: []plugin.PanelContribution{{ID: "main", Slot: "settings.plugin", Title: plugin.LocalizedText{EnUS: "Test panel"}}},
				Views:  []plugin.ViewContribution{{ID: "console", Location: "sidebar", Title: plugin.LocalizedText{EnUS: "Console"}, Entry: "index.html"}},
			},
		},
		Source: plugin.SourceBuiltin, Desired: true,
	}
	if err := mgr.Registry().Register(def); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	if !mgr.Registry().IsActive("vendor.panel") {
		t.Fatal("test panel did not activate")
	}
	return &App{pluginGeneration: pluginGeneration{pluginMgr: mgr}}
}

func TestPanelBridgeConfirmationAndCopy(t *testing.T) {
	a := newPanelBridgeTestApp(t, "ui:notify", "ui:slot")
	result, err := a.PanelBridgeCall("vendor.panel", "ui.confirm", map[string]any{
		"title": "Publish", "message": "Publish this draft?",
		"confirmLabel": "Publish", "cancelLabel": "Keep editing", "danger": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	confirm, ok := result.(panelConfirmRequest)
	if !ok {
		t.Fatalf("confirmation result has type %T", result)
	}
	if confirm.Message != "Publish this draft?" || confirm.ConfirmLabel != "Publish" || !confirm.Danger {
		t.Fatalf("unexpected confirmation: %+v", confirm)
	}
	result, err = a.PanelBridgeCall("vendor.panel", "ui.copy", map[string]any{"text": "first\nsecond"})
	if err != nil {
		t.Fatal(err)
	}
	copyReq, ok := result.(panelCopyRequest)
	if !ok || copyReq.Text != "first\nsecond" {
		t.Fatalf("unexpected copy request: %#v", result)
	}
	result, err = a.PanelBridgeCall("vendor.panel", "ui.copy", map[string]any{"text": ""})
	if err != nil || result.(panelCopyRequest).Text != "" {
		t.Fatalf("empty clipboard text was rejected: %#v, %v", result, err)
	}
	if _, err := a.PanelBridgeCall("vendor.panel", "ui.copy", map[string]any{"text": 42}); err == nil {
		t.Fatal("non-string clipboard input was accepted")
	}
	if _, err := a.PanelBridgeCall("vendor.panel", "ui.confirm", map[string]any{"message": "bad\x00message"}); err == nil {
		t.Fatal("control character in confirmation was accepted")
	}
}

func TestPanelBridgeStorage(t *testing.T) {
	a := newPanelBridgeTestApp(t, "fs:plugin_data")
	if _, err := a.PanelBridgeCall("vendor.panel", "storage.set", map[string]any{
		"key": "draft", "value": map[string]any{"enabled": true},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := a.PanelBridgeCall("vendor.panel", "storage.get", map[string]any{"key": "draft"})
	if err != nil {
		t.Fatal(err)
	}
	got := result.(map[string]any)
	if got["found"] != true {
		t.Fatalf("stored value was not found: %#v", got)
	}
	raw := got["value"].(json.RawMessage)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(value, map[string]any{"enabled": true}) {
		t.Fatalf("stored value = %#v", value)
	}
	result, err = a.PanelBridgeCall("vendor.panel", "storage.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	if keys := result.(map[string]any)["keys"].([]string); !reflect.DeepEqual(keys, []string{"draft"}) {
		t.Fatalf("storage keys = %v", keys)
	}
	result, err = a.PanelBridgeCall("vendor.panel", "storage.delete", map[string]any{"key": "draft"})
	if err != nil || result.(map[string]any)["deleted"] != true {
		t.Fatalf("delete result = %#v, err = %v", result, err)
	}
}

func TestPanelBridgeRejectsUnavailableActions(t *testing.T) {
	a := newPanelBridgeTestApp(t, "ui:slot")
	if _, err := a.PanelBridgeCall("vendor.panel", "storage.set", map[string]any{"key": "draft", "value": true}); err == nil {
		t.Fatal("storage write succeeded without fs:plugin_data")
	}
	if _, err := a.PanelBridgeCall("vendor.panel", "ui.openExternal", map[string]any{"url": "file:///C:/Windows/System32"}); err == nil {
		t.Fatal("non-HTTPS external URL was accepted")
	}
	if _, err := a.PanelBridgeCall("vendor.panel", "file.pick", nil); err == nil {
		t.Fatal("experimental file.pick became available without an implementation")
	}
}

func TestPluginGenerationLivesUntilReload(t *testing.T) {
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	a := &App{cfg: cfg}
	a.initPlugins()
	t.Cleanup(a.shutdownPlugins)
	first := a.currentPlugins()
	if first.pluginMgr == nil || first.lifetime == nil || first.lifetime.Err() != nil {
		t.Fatalf("initial generation not live: %v", a.obs.recentLogs)
	}
	a.reloadPlugins()
	next := a.currentPlugins()
	if first.lifetime.Err() == nil || next.pluginMgr == nil || first.pluginMgr == next.pluginMgr || next.controlGen <= first.controlGen || next.lifetime.Err() != nil {
		t.Fatalf("reload failed to replace active generation: %v", a.obs.recentLogs)
	}
	a.shutdownPlugins()
	if next.lifetime.Err() == nil || a.currentPlugins().pluginMgr != nil {
		t.Fatal("shutdown retained active generation")
	}
}

func TestCanceledPluginStartupRetiresOnlyCurrentMarker(t *testing.T) {
	for _, previous := range []bool{false, true} {
		cfg := config.Default()
		cfg.DataRoot = t.TempDir()
		dir := plugin.NewPluginsLayout(cfg.DataRoot).Root
		if previous {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(plugin.SentinelPath(dir), []byte("2026-01-01T00:00:00Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		a := &App{cfg: cfg, ctx: ctx}
		cancel()
		a.initPlugins()
		if !strings.Contains(strings.Join(a.obs.recentLogs, "\n"), "aborted before reconcile") {
			t.Fatalf("did not reach post-bootstrap cancellation: %v", a.obs.recentLogs)
		}
		if plugin.DidLastStartupCrash(dir) != previous {
			t.Fatalf("cancellation changed prior crash status %t", previous)
		}
	}
}

func TestPluginInitTimeoutRetainsMarkerWhenCloseCancelsLifetime(t *testing.T) {
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.LoadExternal(); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.timeout", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Timeout"}},
		Source:   plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(cancel)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(life)
	reconcile, stop := context.WithTimeout(life, 0)
	defer stop()
	a := &App{}
	reason, canceled := a.pluginInitAbortLocked(0, reconcile.Err(), life.Err())
	if reason != context.DeadlineExceeded.Error() || canceled || life.Err() != nil {
		t.Fatalf("unexpected pre-close abort: %q, canceled=%v, lifetime=%v", reason, canceled, life.Err())
	}
	closeAbortedPlugins(mgr, canceled)
	if life.Err() != context.Canceled || !plugin.DidLastStartupCrash(mgr.Layout().Root) {
		t.Fatalf("disposal must cancel lifetime without clearing the timeout marker: %v", life.Err())
	}
	if _, canceled := a.pluginInitAbortLocked(0, reconcile.Err(), life.Err()); canceled {
		t.Fatal("late lifetime cancellation masked the reconcile timeout")
	}
	if reason, canceled := a.pluginInitAbortLocked(0, nil, life.Err()); reason == "" || !canceled {
		t.Fatal("cancellation between the reconcile and lifetime checks was missed")
	}
}

func TestUnfinishedPluginStartupRetainsMarker(t *testing.T) {
	opts := plugin.ManagerOptions{DataRoot: t.TempDir()}
	mgr, err := plugin.NewManager(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.LoadExternal(); err != nil {
		t.Fatal(err)
	}
	mgr.Close() // Release the OS lock without completing or canceling startup.
	next, err := plugin.NewManager(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if !next.CrashDetected() {
		t.Fatal("unfinished startup was not detected")
	}
}
