package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/webcam"
)

// VMWebcamSettings describes the persisted and live webcam passthrough state
// for a single VM.
type VMWebcamSettings struct {
	Supported        bool                  `json:"supported"`
	RuntimeSupported bool                  `json:"runtime_supported"`
	Enabled          bool                  `json:"enabled"`
	DeviceID         string                `json:"device_id"`
	Running          bool                  `json:"running"`
	Attached         bool                  `json:"attached"`
	Streaming        bool                  `json:"streaming"`
	LastError        string                `json:"last_error,omitempty"`
	Cameras          []webcam.CameraDevice `json:"cameras"`
}

// GetVMWebcamSettings returns the webcam passthrough configuration, live bridge
// status, and selectable host cameras for the requested VM.
func (a *App) GetVMWebcamSettings(driverID, name string) (VMWebcamSettings, error) {
	vm, err := a.resolveVMInfo(driverID, name)
	if err != nil {
		return VMWebcamSettings{}, err
	}
	ref := vm.Ref()
	supported := host.Platform().Webcam && ref.DriverID == driver.BuiltinReimsMacOSDriverID
	runtimeSupported := false
	if supported {
		runtimeSupported = a.runtimeSupportsWebcam(a.baseCtx())
	}
	rec, err := a.webcamManager().ReadRecord(vm.Directory)
	if err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: could not read webcam config: "+err.Error())
		rec = webcam.Record{Version: 1, Enabled: false}
	}
	cams := []webcam.CameraDevice{}
	if supported {
		if list, lerr := a.webcamManager().ListCameras(); lerr == nil && len(list) > 0 {
			cams = list
		}
	}
	st := a.webcamManager().Status(ref.Key())
	return VMWebcamSettings{
		Supported:        supported,
		RuntimeSupported: runtimeSupported,
		Enabled:          rec.Enabled,
		DeviceID:         rec.DeviceID,
		Running:          vm.State == "running",
		Attached:         st.Attached,
		Streaming:        st.Streaming,
		LastError:        st.LastError,
		Cameras:          cams,
	}, nil
}

// SetVMWebcamSettings persists the VM's webcam toggle and selected host camera,
// applying attach/detach immediately when the VM is running.
func (a *App) SetVMWebcamSettings(driverID, name string, enabled bool, deviceID string) (VMWebcamSettings, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return VMWebcamSettings{}, err
	}
	vm, err := a.resolveVMInfo(driverID, name)
	if err != nil {
		return VMWebcamSettings{}, err
	}
	ref := vm.Ref()
	if !host.Platform().Webcam || ref.DriverID != driver.BuiltinReimsMacOSDriverID {
		return VMWebcamSettings{}, errors.ErrUnsupported
	}
	deviceID = strings.TrimSpace(deviceID)
	if enabled && !a.runtimeSupportsWebcam(a.baseCtx()) {
		return VMWebcamSettings{}, errors.New("active runtime does not support usb-redir webcam passthrough")
	}
	prevRec, prevErr := a.webcamManager().ReadRecord(vm.Directory)
	if err := a.webcamManager().SaveRecord(vm.Directory, webcam.Record{
		Version:  1,
		Enabled:  enabled,
		DeviceID: deviceID,
	}); err != nil {
		return VMWebcamSettings{}, err
	}
	if vm.State == "running" {
		if enabled {
			ctx, cancel := context.WithTimeout(a.baseCtx(), 15*time.Second)
			err = a.webcamManager().Attach(ctx, ref.Key(), vm.Directory, deviceID)
			cancel()
			if err != nil {
				if prevErr == nil {
					_ = a.webcamManager().SaveRecord(vm.Directory, prevRec)
				}
				return VMWebcamSettings{}, err
			}
		} else {
			ctx, cancel := context.WithTimeout(a.baseCtx(), 5*time.Second)
			if derr := a.webcamManager().Detach(ctx, ref.Key(), vm.Directory); derr != nil {
				a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: webcam detach failed: "+derr.Error())
			}
			cancel()
		}
	}
	a.emitStateChanged()
	return a.GetVMWebcamSettings(driverID, name)
}

func (a *App) webcamManager() *webcam.Manager {
	a.display.webcamMu.Lock()
	defer a.display.webcamMu.Unlock()
	if a.display.webcam == nil {
		a.display.webcam = webcam.NewManager(func(vmKey, line string) {
			a.emitLog(vmKey, line)
		})
	}
	return a.display.webcam
}

func (a *App) runtimeSupportsWebcam(ctx context.Context) bool {
	if !host.Platform().Webcam {
		return false
	}
	cfg := a.runtimeConfig()
	active, err := rt.ResolveActive(&cfg)
	return err == nil && active != nil && active.SupportsUSBRedir(ctx)
}

func (a *App) syncVMWebcamOnStart(ref driver.VMRef, vmDir string) {
	if ref.DriverID != driver.BuiltinReimsMacOSDriverID || vmDir == "" {
		return
	}
	rec, err := a.webcamManager().ReadRecord(vmDir)
	if err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: could not read webcam config: "+err.Error())
		return
	}
	if !rec.Enabled {
		return
	}
	gen := a.webcamManager().Generation(ref.Key())
	go func() {
		ctx, cancel := context.WithTimeout(a.baseCtx(), 15*time.Second)
		defer cancel()
		if !a.runtimeSupportsWebcam(ctx) {
			a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: webcam passthrough disabled because active runtime lacks usb-redir support")
			return
		}
		if err := a.webcamManager().AttachIfGeneration(ctx, ref.Key(), vmDir, rec.DeviceID, gen); err != nil {
			a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: webcam attach failed: "+err.Error())
		}
	}()
}

func (a *App) detachVMWebcamForSuspend(ctx context.Context, ref driver.VMRef, vmDir string) {
	if ref.DriverID != driver.BuiltinReimsMacOSDriverID {
		return
	}
	if !a.webcamManager().Status(ref.Key()).Attached {
		return
	}
	detachCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.webcamManager().Detach(detachCtx, ref.Key(), vmDir); err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, "Warning: webcam detach before suspend failed: "+err.Error())
	}
}

func (a *App) stopVMWebcam(ref driver.VMRef) {
	a.webcamManager().StopLocal(ref.Key())
}

func (a *App) closeWebcams() {
	a.display.webcamMu.Lock()
	mgr := a.display.webcam
	a.display.webcamMu.Unlock()
	if mgr != nil {
		mgr.CloseAll()
	}
}
