package corehost

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type dynamicApp struct{ *testApp }

func payload() map[string]any {
	return map[string]any{"array": []any{true, nil, "😀", float64(42)}, "nested": map[string]any{"empty": []any{}}}
}
func checkPayload(v map[string]any) error {
	if !reflect.DeepEqual(v, payload()) {
		return errors.New("dynamic argument changed")
	}
	return nil
}

func (a dynamicApp) InvokePluginCommand(id, method string, v map[string]any) (any, error) {
	if method == "bad" {
		return make(chan int), nil
	}
	if err := checkPayload(v); err != nil {
		return nil, err
	}
	data, err := json.Marshal(v)
	return json.RawMessage(data), err
}
func (a dynamicApp) PanelBridgeCall(id, method string, v map[string]any) (any, error) {
	return v, checkPayload(v)
}
func (a dynamicApp) SetDriverOptions(id, name string, v map[string]any) error { return checkPayload(v) }
func (a dynamicApp) SetPluginSettings(id, name string, v map[string]any) error {
	return checkPayload(v)
}
func (a dynamicApp) GetPluginSettings(id, name string) map[string]any { return payload() }
func (a dynamicApp) GetVMPluginSettings(name string) map[string]map[string]any {
	return map[string]map[string]any{"id": payload()}
}
func (a dynamicApp) PreflightAutoInstall(string, string, string, string) (map[string]any, error) {
	return payload(), nil
}
func (a dynamicApp) StartAutoInstall(app.AutoInstallStartRequest) (map[string]any, error) {
	return payload(), nil
}
func (a dynamicApp) ResumeAutoInstall(string, string, string) (map[string]any, error) {
	return payload(), nil
}
func (a dynamicApp) GetAutoInstallStatus(string, string, string) (map[string]any, error) {
	return payload(), nil
}
func (a dynamicApp) GetAutoInstallDiagnosticSummary(string, string, string) (map[string]any, error) {
	return payload(), nil
}
func (a dynamicApp) CreateVMWithDriver(r driver.CreateRequest) error { return checkPayload(r.Options) }
func (a dynamicApp) GetVMInfo(string, string) (driver.VMInfo, error) {
	return driver.VMInfo{DriverData: payload()}, nil
}
func (a dynamicApp) GetCreatePlan(app.CreatePlanRequest) (app.CreatePlan, error) {
	return app.CreatePlan{Options: payload()}, nil
}
func (a dynamicApp) GetPluginUIContributions() app.PluginUIContributions {
	return app.PluginUIContributions{VMTemplates: []plugin.VMTemplateContribution{{Defaults: payload()}}}
}
func (a dynamicApp) ListPlugins() []plugin.PluginInfo {
	return []plugin.PluginInfo{{Settings: &plugin.SettingsSchema{Properties: map[string]plugin.SettingProperty{"k": {Default: payload()}}}}}
}
func (a dynamicApp) GetTasks() []app.Task                { return nil }
func (a dynamicApp) ListDrivers() []driver.DriverSummary { return []driver.DriverSummary{} }

// Infer native DTOs from the existing binding without coupling the test to
// the native driver package.
type validationApp[I, O any] struct{ dynamicApp }

func (a validationApp[I, O]) ValidateCreate(I) []O {
	data, _ := json.Marshal([]any{map[string]any{"params": payload()}})
	var issues []O
	if err := json.Unmarshal(data, &issues); err != nil {
		panic(err)
	}
	return issues
}
func validation[I, O any](a dynamicApp, _ func(I) []O) validationApp[I, O] {
	return validationApp[I, O]{a}
}
func validate[I, O any](fn func(I) []O) []O { var in I; return fn(in) }

func TestDynamicJSON(t *testing.T) {
	f := setup(t)
	f.connect(t, validation(dynamicApp{&f.testApp}, f.App.ValidateCreate), nil, nil)
	f.ready(t)
	p := f.rpc
	check := func(got any, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, payload()) {
			t.Fatalf("got %#v, %v", got, err)
		}
	}
	input := map[string]any{"array": json.RawMessage(`[true,null,"😀",42]`), "nested": map[string]any{"empty": []any{}}}
	check(p.InvokePluginCommand("", "", input))
	check(p.PanelBridgeCall("", "", input))
	for _, err := range []error{p.SetDriverOptions("", "", input), p.SetPluginSettings("", "", input), p.CreateVMWithDriver(driver.CreateRequest{Options: input})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	check(p.GetPluginSettings("", ""), nil)
	check(p.GetVMPluginSettings("")["id"], nil)
	check(p.PreflightAutoInstall("", "", "", ""))
	check(p.StartAutoInstall(app.AutoInstallStartRequest{}))
	check(p.ResumeAutoInstall("", "", ""))
	check(p.GetAutoInstallStatus("", "", ""))
	check(p.GetAutoInstallDiagnosticSummary("", "", ""))
	info, err := p.GetVMInfo("", "")
	check(info.DriverData, err)
	plan, err := p.GetCreatePlan(app.CreatePlanRequest{})
	check(plan.Options, err)
	check(validate(p.ValidateCreate)[0].Params, nil)
	check(p.GetPluginUIContributions().VMTemplates[0].Defaults, nil)
	check(p.ListPlugins()[0].Settings.Properties["k"].Default, nil)
	if p.GetTasks() != nil || p.ListDrivers() == nil {
		t.Fatal("lost null vs empty slice")
	}
	if _, err := p.InvokePluginCommand("", "bad", nil); err == nil {
		t.Fatal("invalid return marshaled")
	}
	if _, err := p.PanelBridgeCall("", "", map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("invalid argument marshaled")
	}
}
