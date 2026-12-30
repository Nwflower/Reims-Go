// Package lifecycle provides the single driver-routed VM lifecycle used by GUI and CLI.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/usbredir"
)

type PayloadFn func(context.Context, driver.Driver, driver.VMInfo, plugin.BeforeStartPayload) (plugin.BeforeStartPayload, error)

type Service struct {
	reg       *plugin.Registry
	router    *driver.Router
	payloadFn PayloadFn
	usbRedir  *usbredir.Coordinator
}

func New(reg *plugin.Registry, router *driver.Router, payloadFn PayloadFn) *Service {
	return &Service{
		reg:       reg,
		router:    router,
		payloadFn: payloadFn,
		usbRedir:  usbredir.NewCoordinator(nil),
	}
}

// USBRedir returns the shared per-VM USB redirection coordinator serialized
// with Stop and Suspend lifecycle transitions.
func (s *Service) USBRedir() *usbredir.Coordinator {
	if s == nil {
		return nil
	}
	return s.usbRedir
}

func (s *Service) List(ctx context.Context) ([]driver.VMInfo, error) { return s.router.ListAllVMs(ctx) }

func (s *Service) Resolve(ctx context.Context, driverID, name string) (driver.Driver, driver.VMInfo, error) {
	if driverID != "" {
		return s.router.ResolveRef(ctx, driver.NewVMRef(driverID, name))
	}
	return s.router.ResolveVM(ctx, name)
}

// ResolveForDelete also finds registered VMs whose configuration cannot be loaded.
func (s *Service) ResolveForDelete(ctx context.Context, driverID, name string) (driver.Driver, driver.VMInfo, error) {
	if driverID != "" {
		return s.router.ResolveRefForDelete(ctx, driver.NewVMRef(driverID, name))
	}
	return s.router.ResolveVMForDelete(ctx, name)
}

func defaultPayload(d driver.Driver, vm driver.VMInfo) plugin.BeforeStartPayload {
	p := plugin.BeforeStartPayload{VMName: vm.Name, VMSettingsKey: vm.Ref().Key(), VMDir: vm.Directory, DriverID: d.ID(),
		RuntimeKind: d.RuntimeKind(), VMCaps: d.Capabilities(), State: vm.State}
	if vm.DriverData != nil {
		p.ExtraArgs, _ = vm.DriverData["extra_args"].(string)
		p.HasInstaller, _ = vm.DriverData["has_installer"].(bool)
		p.InstallerPath, _ = vm.DriverData["installer_path"].(string)
	}
	return p
}

func (s *Service) Set(ctx context.Context, ref driver.VMRef, changes map[string]any, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	return SetResolved(ctx, d, vm, changes, stdout, stderr)
}

// SetResolved validates and writes using the same driver instance whose schema
// the caller just checked, even if a plugin reload races with the request.
func SetResolved(ctx context.Context, d driver.Driver, vm driver.VMInfo, changes map[string]any, stdout, stderr io.Writer) error {
	req := driver.SetRequest{Name: vm.Name, Changes: changes}
	if issues := d.ValidateSet(ctx, req); len(issues) > 0 {
		return fmt.Errorf("%s", issues[0].Message)
	}
	return d.Set(ctx, req, stdout, stderr)
}

func (s *Service) Start(ctx context.Context, ref driver.VMRef, stdout, stderr io.Writer) (driver.StartResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	ref = vm.Ref()
	payload := defaultPayload(d, vm)
	if s.payloadFn != nil {
		var payloadErr error
		payload, payloadErr = s.payloadFn(ctx, d, vm, payload)
		if payloadErr != nil {
			return driver.StartResult{}, payloadErr
		}
	}
	var intents []plugin.StartIntent
	var active map[string]bool
	if s.reg != nil {
		active = s.reg.ActivePluginIDs()
		intents, err = s.reg.Hooks().DispatchBeforeStart(ctx, payload)
		if err != nil {
			return driver.StartResult{}, err
		}
	}
	result, err := d.Start(ctx, driver.StartRequest{Ref: ref, Intents: intents, ActivePlugins: active, Stdout: stdout, Stderr: stderr})
	if err != nil {
		return driver.StartResult{}, err
	}
	s.emitAfterStart(ref, vm, result)
	return result, nil
}

func (s *Service) emitAfterStart(ref driver.VMRef, vm driver.VMInfo, result driver.StartResult) {
	if s.reg == nil {
		return
	}
	ev := plugin.VMEventPayload{VMName: ref.Name, VMDir: vm.Directory, DriverID: ref.DriverID}
	if !driver.IsHosted(vm.Capabilities) {
		for _, action := range result.PostStart {
			if action.Kind == "qmp.watch_cold_reboot" {
				ev.QMPAddr, _ = action.Params["qmp_addr"].(string)
			}
		}
	}
	s.reg.Hooks().DispatchObserve(plugin.EventVMAfterStart, ev)
}

// Phase reports whether a VM is in its normal, installer or recovery phase.
// A driver without PhaseReporter falls back to the phase in its VM info.
func (s *Service) Phase(ctx context.Context, ref driver.VMRef) (string, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return "", err
	}
	if pr, ok := d.(driver.PhaseReporter); ok {
		if phase, perr := pr.Phase(ctx, vm.Name); perr == nil {
			return phase, nil
		}
	}
	if vm.Phase != "" {
		return vm.Phase, nil
	}
	return driver.PhaseNormal, nil
}

func (s *Service) StartNamed(ctx context.Context, driverID, name string, stdout, stderr io.Writer) (driver.StartResult, error) {
	return s.Start(ctx, driver.VMRef{DriverID: driverID, Name: name}, stdout, stderr)
}

func (s *Service) InvokeAction(ctx context.Context, ref driver.VMRef, action string, params map[string]any) (any, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return nil, err
	}
	actions, ok := d.(driver.ActionDriver)
	if !ok {
		return nil, fmt.Errorf("driver %q does not support action %q", d.ID(), action)
	}
	return actions.InvokeAction(ctx, vm.Name, action, params)
}

func (s *Service) ReadLogs(ctx context.Context, ref driver.VMRef, serial bool) (string, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return "", err
	}
	logs, ok := d.(driver.LogDriver)
	if !ok {
		return "", fmt.Errorf("driver %q does not expose VM logs", d.ID())
	}
	return logs.ReadLogs(ctx, vm.Name, serial)
}

func (s *Service) Delete(ctx context.Context, ref driver.VMRef, keepFiles bool, stdout, stderr io.Writer) error {
	d, vm, err := s.ResolveForDelete(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	return s.DeleteResolved(ctx, d, vm, keepFiles, stdout, stderr)
}

// DeleteResolved uses the VM resolved for the caller's deletion flow.
func (s *Service) DeleteResolved(ctx context.Context, d driver.Driver, vm driver.VMInfo, keepFiles bool, stdout, stderr io.Writer) error {
	err := d.Delete(ctx, vm.Name, keepFiles, stdout, stderr)
	unregistered := err == nil
	if err != nil {
		var postDelete interface{ VMUnregistered() bool }
		if errors.As(err, &postDelete) && postDelete.VMUnregistered() {
			unregistered = true
		}
	}
	if unregistered && s.reg != nil {
		s.reg.Hooks().DispatchObserve(plugin.EventVMDeleted, plugin.VMEventPayload{VMName: vm.Name, VMDir: vm.Directory, DriverID: d.ID()})
	}
	return err
}

func (s *Service) Stop(ctx context.Context, ref driver.VMRef, force bool, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	if s.reg != nil {
		s.reg.Hooks().DispatchBeforeStop(ctx, plugin.VMEventPayload{VMName: vm.Name, VMDir: vm.Directory, DriverID: d.ID()})
	}
	if s.usbRedir != nil {
		s.usbRedir.StopLocal(vm.Ref().Key())
	}
	if err := d.Stop(ctx, ref.Name, force, stdout, stderr); err != nil {
		return err
	}
	if s.reg != nil {
		s.reg.Hooks().DispatchObserve(plugin.EventVMAfterStop, plugin.VMEventPayload{VMName: vm.Name, VMDir: vm.Directory, DriverID: d.ID()})
	}
	return nil
}

func (s *Service) Suspend(ctx context.Context, ref driver.VMRef, progress func(driver.SuspendProgress), stdout, stderr io.Writer) (driver.SuspendResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	sd, ok := driver.SuspendDriverOf(d)
	if !ok {
		return driver.SuspendResult{}, fmt.Errorf("driver %q does not support suspend", d.ID())
	}
	ref = vm.Ref()
	ev := plugin.VMEventPayload{VMName: ref.Name, VMDir: vm.Directory, DriverID: ref.DriverID}
	if s.reg != nil {
		s.reg.Hooks().DispatchBeforeStop(ctx, ev)
	}
	if s.usbRedir != nil {
		releaseUSB, uerr := s.usbRedir.BeginSuspend(ctx, ref.Key(), qmp.SocketLocation{
			Directory: vm.Directory,
			Name:      vm.Name,
		})
		if uerr != nil {
			return driver.SuspendResult{}, fmt.Errorf("detach USB redirection before suspend: %w", uerr)
		}
		defer releaseUSB()
	}
	res, err := sd.Suspend(ctx, driver.SuspendRequest{Ref: ref, Progress: progress, Stdout: stdout, Stderr: stderr})
	if err != nil {
		return driver.SuspendResult{}, err
	}
	if s.reg != nil {
		s.reg.Hooks().DispatchObserve(plugin.EventVMAfterStop, ev)
	}
	return res, nil
}

func (s *Service) Resume(ctx context.Context, ref driver.VMRef, extraEnv []string, stdout, stderr io.Writer) (driver.StartResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	sd, ok := driver.SuspendDriverOf(d)
	if !ok {
		return driver.StartResult{}, fmt.Errorf("driver %q does not support resume", d.ID())
	}
	ref = vm.Ref()
	result, err := sd.Resume(ctx, driver.ResumeRequest{Ref: ref, ExtraEnv: extraEnv, Stdout: stdout, Stderr: stderr})
	if err != nil {
		return driver.StartResult{}, err
	}
	s.emitAfterStart(ref, vm, result)
	return result, nil
}

func (s *Service) DiscardSuspend(ctx context.Context, ref driver.VMRef) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	sd, ok := driver.SuspendDriverOf(d)
	if !ok {
		return fmt.Errorf("driver %q does not support suspend", d.ID())
	}
	return sd.DiscardSuspend(ctx, vm.Name)
}
