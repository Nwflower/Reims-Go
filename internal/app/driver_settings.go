package app

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
)

// SetDriverOptions applies a hosted driver's declared settings to an explicit VM.
func (a *App) SetDriverOptions(driverID, name string, changes map[string]any) error {
	if strings.TrimSpace(driverID) == "" || strings.TrimSpace(name) == "" || len(changes) == 0 {
		return errors.New("expected a driver, VM name and settings")
	}
	release, err := a.beginVMStart()
	if err != nil {
		return err
	}
	defer release()
	svc, err := a.requireLifecycleService()
	if err != nil {
		return err
	}
	ctx := a.baseCtx()
	d, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	if vm.State != "stopped" || !driver.IsHosted(d.Capabilities()) || vm.DriverUnavailable {
		return errors.New("settings require a stopped VM and an available hosted driver")
	}
	schema := d.SettingsSchema()
	if schema == nil {
		return errors.ErrUnsupported
	}
	for key, value := range changes {
		prop, ok := schema.Properties[key]
		scope := panelSettingScope(schema, key)
		_, present := vm.DriverData[key]
		if !ok || !present || prop.Secret || (scope != "vm" && scope != "both") ||
			key == "__proto__" || key == "constructor" || key == "prototype" || len(schema.Order) > 0 && !slices.Contains(schema.Order, key) {
			return errors.ErrUnsupported
		}
		if err := panelValidateSettingValue(prop, value); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	if err := lifecycle.SetResolved(ctx, d, vm, changes, io.Discard, io.Discard); err != nil {
		return err
	}
	a.recordVMSettingsApplied(vm.Ref().Key(), vm.Name, 0)
	a.wakePoll()
	a.emitStateChanged()
	return nil
}
