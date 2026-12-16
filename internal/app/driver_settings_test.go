package app

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type settingsDriver struct{ *appSecondDriver }

func (*settingsDriver) Capabilities() []string { return []string{driver.CapHosted} }
func (*settingsDriver) SettingsSchema() *plugin.SettingsSchema {
	return &plugin.SettingsSchema{Scope: "vm", Properties: map[string]plugin.SettingProperty{
		"cpus": {Type: "integer"}, "other": {Type: "string", Scope: "app"}, "protected": {Type: "string", Secret: true}, "missing": {Type: "string"},
	}}
}

func TestHostedSettingsRequireExplicitDriverAndSchema(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	register := func(id string) *settingsDriver {
		d := &settingsDriver{&appSecondDriver{id: id, vms: []driver.VMInfo{{Name: "same", State: "stopped", DriverData: map[string]any{"cpus": 4, "other": "", "protected": ""}}}}}
		if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: id, Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, s *plugin.Scope) error { reg.RegisterGuestDriver(s, id, d); return nil }}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	first, second := register("test.driver.first"), register("test.driver.second")
	reg.Reconcile(t.Context())
	router := driver.NewRouter(reg, nil)
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, driverRouter: router, lifecycleSvc: lifecycle.New(reg, router, nil)}
	info, err := a.GetVMInfo(second.ID(), "same")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := info.DriverData["protected"]; ok {
		t.Fatal("secret in public driver data")
	}
	if _, ok := second.vms[0].DriverData["protected"]; !ok {
		t.Fatal("mutated driver state")
	}
	change := map[string]any{"cpus": float64(6)}
	if err := a.SetDriverOptions(second.ID(), "same", change); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"cpus", "other", "protected", "missing", "unknown"} {
		if err := a.SetDriverOptions(second.ID(), "same", map[string]any{field: "invalid"}); err == nil {
			t.Fatal(field)
		}
	}
	if a.SetDriverOptions("", "same", change) == nil {
		t.Fatal("ambiguous VM")
	}
	second.vms[0].State = "running"
	if a.SetDriverOptions(second.ID(), "same", change) == nil {
		t.Fatal("live write")
	}
	second.vms[0].State = "stopped"
	a.shell.migratingData = true
	if a.SetDriverOptions(second.ID(), "same", change) == nil || first.sets != 0 || second.sets != 1 {
		t.Fatal("unexpected driver write")
	}
}
