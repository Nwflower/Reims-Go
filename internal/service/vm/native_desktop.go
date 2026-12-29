package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/vmmadapter"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// NativeRuntimeResolver supplies the installed binaries and launch hooks.
// VM identity and the commit callback always come from the desktop.
type NativeRuntimeResolver func(context.Context, *config.Config, string) (NativeHandoffRequest, error)

// CheckNativeTarget rejects unsupported requests before canceling active creates.
// The agent currently reads vmmdriver.VMConfig for its reims-vmm adapter.
func CheckNativeTarget(ref driver.VMRef) error {
	if ref.DriverID != vmmdriver.DriverID || ref.Name == "" {
		return errors.New("native mode requires a Linux (reims-vmm) virtual machine")
	}
	return nil
}

// HandoffVM resolves a desktop selection only after the shell has frozen and
// drained launches. Reject suspended targets even though other VMs may sleep.
func (s *NativeHandoffService) HandoffVM(ctx context.Context, cfg *config.Config, ref driver.VMRef, resolve NativeRuntimeResolver, commit func() error) (result error) {
	if err := CheckNativeTarget(ref); err != nil {
		return err
	}
	// App has drained its local operations and holds the location lock.
	// Drain other processes before resolving even the selected VM. On ACK
	// the supervisor already owns the session lock, excluding new writers.
	if runtime.GOOS == "windows" {
		thaw, err := config.FreezeVMAdmission(ctx, cfg.DataRoot, "desktop native handoff")
		if err != nil {
			return err
		}
		defer func() {
			if errors.Is(result, ErrAgentTerminationUnconfirmed) {
				return
			}
			err := thaw()
			if result != nil {
				result = errors.Join(result, err)
			} else if err != nil {
				// A cleanup failure cannot roll back an acknowledged handoff.
				fmt.Fprintln(os.Stderr, err)
			}
		}()
	}
	d, vm, err := s.lc.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	if vm.Ref() != ref || vm.State != "stopped" || !filepath.IsAbs(vm.Directory) {
		return fmt.Errorf("native mode requires a stopped VM with a known directory: %s", ref.Key())
	}
	_, display := driver.NativeDisplayDriverOf(d)
	if d.RuntimeKind() != rt.ReimsVMMKind || !display || vm.Headless || !driver.HasCapability(vm.Capabilities, driver.CapNativeDisplay) {
		return fmt.Errorf("native mode requires a native display window for %s", vm.Name)
	}
	if resolve == nil {
		resolve = resolveNativeRuntime
	}
	req, err := resolve(ctx, cfg, d.RuntimeAPIRange())
	if err != nil {
		return err
	}
	req.DataRoot, req.VMDir, req.VMName = cfg.DataRoot, vm.Directory, vm.Name
	req.ConfigPath = filepath.Join(vm.Directory, "reims-vmm.json")
	req.CommitShellQuit = commit
	req.target = &ref
	return s.HandoffToNativeAgent(ctx, req)
}

func resolveNativeRuntime(ctx context.Context, cfg *config.Config, apiRange string) (NativeHandoffRequest, error) {
	var req NativeHandoffRequest
	self, err := os.Executable()
	if err != nil {
		return req, err
	}
	req.AgentExe, err = discoverNativeHost(self)
	if err != nil {
		return req, err
	}
	inst, err := rt.ResolveForKind(cfg, rt.ReimsVMMKind)
	if err != nil {
		return req, err
	}
	if err := rt.CheckCompatibility(rt.ReimsVMMKind, apiRange, *inst); err != nil {
		return req, err
	}
	req.VMMExe = inst.ControlPath()
	caps, err := vmmadapter.ProbeBinaryCapabilities(ctx, req.VMMExe)
	if err != nil {
		return req, err
	}
	if !caps.NativeFullscreen {
		return req, errors.New("installed reims-vmm does not support native fullscreen")
	}
	req.VMMSHA256 = caps.SHA256
	return req, nil
}
