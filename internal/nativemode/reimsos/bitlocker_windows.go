//go:build windows

package reimsos

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

// A synchronous SWbem call cannot be interrupted safely. Only the worker
// releases its slot, after COM teardown, even if the caller timed out.
var wmiSlot = make(chan struct{}, 1)
var errWMIBusy = errors.New("BitLocker WMI probe still running")

// Avoid initializing COM and the restricted encryption provider for a
// filtered token. A failed token check also leaves all evidence unknown.
func queryBitLocker() ([]encryptionStatus, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil, windows.ERROR_ACCESS_DENIED
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return runWMI(ctx, bitLockerVolumes)
}

func runWMI(ctx context.Context, execute func(context.Context) ([]encryptionStatus, error)) ([]encryptionStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case wmiSlot <- struct{}{}:
	default:
		return nil, errWMIBusy
	}
	type result struct {
		rows []encryptionStatus
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rows, err := execute(ctx)
		<-wmiSlot
		done <- result{rows, err}
	}()
	select {
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.rows, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func bitLockerVolumes(ctx context.Context) ([]encryptionStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	if err != nil && err != windows.Errno(windows.S_FALSE) {
		return nil, err
	}
	defer windows.CoUninitialize()

	// CLSID_SWbemLocator, local server only. Do not enable privileges.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	obj, err := ole.CreateInstance(ole.NewGUID("{76A64158-CB41-11D1-8B02-00600806D9B6}"), ole.IID_IUnknown)
	if err != nil {
		return nil, err
	}
	defer obj.Release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	locator, err := obj.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return nil, err
	}
	defer locator.Release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	service, err := wmiObject(locator.CallMethod("ConnectServer", ".", `root\CIMV2\Security\MicrosoftVolumeEncryption`))
	if err != nil {
		return nil, err
	}
	defer service.Release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	volumes, err := wmiObject(service.CallMethod("InstancesOf", "Win32_EncryptableVolume"))
	if err != nil {
		return nil, err
	}
	defer volumes.Release()

	// Count and fetch every item. A failed enumerator must not look like
	// end-of-sequence, even after all requested volumes were seen.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	count, err := wmiUint32(volumes.GetProperty("Count"))
	if err != nil {
		return nil, err
	}
	var rows []encryptionStatus
	for i := uint32(0); i < count; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		volume, err := wmiObject(volumes.CallMethod("ItemIndex", int32(i)))
		if err != nil {
			return nil, err
		}
		row, err := bitLockerVolume(ctx, volume)
		volume.Release()
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Transfer the returned VT_DISPATCH reference to the caller for Release.
func wmiObject(v *ole.VARIANT, err error) (*ole.IDispatch, error) {
	if err == nil && v != nil && v.ToIDispatch() != nil {
		return v.ToIDispatch(), nil
	}
	if v != nil {
		v.Clear()
	}
	if err == nil {
		err = fmt.Errorf("missing WMI object")
	}
	return nil, err
}

func wmiUint32(v *ole.VARIANT, err error) (uint32, error) {
	if v != nil {
		defer v.Clear()
	}
	if err != nil {
		return 0, err
	}
	// Automation commonly represents CIM_UINT32 as VT_I4.
	if v == nil || (v.VT != ole.VT_I4 && v.VT != ole.VT_UI4) || (v.VT == ole.VT_I4 && int32(v.Val) < 0) {
		return 0, fmt.Errorf("invalid WMI integer")
	}
	return uint32(v.Val), nil
}

func bitLockerVolume(ctx context.Context, volume *ole.IDispatch) (encryptionStatus, error) {
	var row encryptionStatus
	if err := ctx.Err(); err != nil {
		return row, err
	}
	id, err := volume.GetProperty("DeviceID")
	if id != nil {
		defer id.Clear()
	}
	if err != nil {
		return row, err
	}
	if id == nil || !volumeUUID.MatchString(normalizeVolume(id.ToString())) {
		return row, fmt.Errorf("invalid BitLocker device ID")
	}
	row.ID = id.ToString()
	err = row.queryStatus(func(method string, args ...any) (*ole.VARIANT, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return volume.CallMethod(method, args...)
	})
	return row, err
}

type wmiCall func(string, ...any) (*ole.VARIANT, error)

// Invoke only the three read methods in Win32_EncryptableVolume.mof.
// IDispatch success alone does not imply provider success.
func (call wmiCall) checked(method string, args ...any) error {
	code, err := wmiUint32(call(method, args...))
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if code != 0 {
		return fmt.Errorf("%s returned %#x", method, code)
	}
	return nil
}

func (row *encryptionStatus) queryStatus(call wmiCall) error {
	var protection ole.VARIANT
	p, err := wmiUint32(&protection, call.checked("GetProtectionStatus", &protection))
	if err != nil {
		return err
	}
	// ConversionStatus, EncryptionPercentage, EncryptionFlags, WipingStatus,
	// WipingPercentage are OUT parameters. PrecisionFactor is the final IN.
	var out [5]ole.VARIANT
	for i := 1; i < len(out); i++ {
		defer out[i].Clear()
	}
	err = call.checked("GetConversionStatus", &out[0], &out[1], &out[2], &out[3], &out[4], 0)
	c, err := wmiUint32(&out[0], err)
	if err != nil {
		return err
	}
	row.Protection, row.Conversion = &p, &c
	if c != 1 {
		return nil
	}
	// Only numerical passwords and passphrases can satisfy the data
	// volume policy. Query their presence without reading key material.
	for _, kind := range []int{3, 8} {
		found, err := call.hasProtector(kind)
		if err != nil {
			return err
		}
		if found {
			row.Types = append(row.Types, kind)
		}
	}
	return nil
}

func (call wmiCall) hasProtector(kind int) (bool, error) {
	var ids ole.VARIANT
	defer ids.Clear()
	if err := call.checked("GetKeyProtectors", kind, &ids); err != nil {
		return false, err
	}
	return protectorIDsPresent(&ids)
}
