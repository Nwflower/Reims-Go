package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// FIDODeviceIDPrefix is the QEMU peripheral ID prefix used for hot-plugged
	// FIDO2 usb-redir devices.
	FIDODeviceIDPrefix = "reims_fido_"
	// FIDOChardevIDPrefix is the QEMU chardev ID prefix paired with FIDODeviceIDPrefix.
	FIDOChardevIDPrefix = "reims_fido_ch_"

	usbRedirDetachMaxWait = 3 * time.Second
)

var usbRedirDetachPollInterval = 50 * time.Millisecond

// FIDOChardevIDForDevice derives the paired chardev ID for a hot-plugged FIDO
// device ID created with FIDODeviceIDPrefix.
func FIDOChardevIDForDevice(deviceID string) string {
	suffix, ok := strings.CutPrefix(deviceID, FIDODeviceIDPrefix)
	if !ok || suffix == "" {
		return ""
	}
	return FIDOChardevIDPrefix + suffix
}

// HotpluggedFIDODevicesAt connects to sockPath and returns the peripheral IDs
// of all currently attached FIDO2 usb-redir devices under /machine/peripheral.
func HotpluggedFIDODevicesAt(ctx context.Context, sockPath string) ([]string, error) {
	conn, err := Dial(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return conn.HotpluggedFIDODevices()
}

// HotpluggedFIDODevices returns the peripheral IDs of all hot-plugged FIDO2
// usb-redir devices currently attached to the VM.
func (c *Conn) HotpluggedFIDODevices() ([]string, error) {
	raw, err := c.Query("qom-list", map[string]any{"path": "/machine/peripheral"})
	if err != nil {
		return nil, err
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode qom-list: %w", err)
	}
	var devs []string
	for _, it := range items {
		if strings.HasPrefix(it.Name, FIDODeviceIDPrefix) {
			devs = append(devs, it.Name)
		}
	}
	return devs, nil
}

// HasHotpluggedFIDOAt checks whether the QEMU instance at sockPath currently
// has any hot-plugged FIDO2 usb-redir device attached under /machine/peripheral.
func HasHotpluggedFIDOAt(ctx context.Context, sockPath string) (bool, error) {
	devs, err := HotpluggedFIDODevicesAt(ctx, sockPath)
	return len(devs) > 0, err
}

// HasHotpluggedFIDO reports whether any hot-plugged FIDO2 usb-redir device is
// currently attached to the VM.
func (c *Conn) HasHotpluggedFIDO() (bool, error) {
	devs, err := c.HotpluggedFIDODevices()
	return len(devs) > 0, err
}

// SupportsUSBRedir probes the running QEMU instance for the `usb-redir` device
// type so older runtimes without libusbredir degrade cleanly.
func (c *Conn) SupportsUSBRedir() (bool, error) {
	raw, err := c.Query("qom-list-types", map[string]any{"implements": "usb-device"})
	if err != nil {
		return false, err
	}
	var types []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &types); err != nil {
		return false, fmt.Errorf("decode qom-list-types: %w", err)
	}
	for _, t := range types {
		if t.Name == "usb-redir" {
			return true, nil
		}
	}
	return false, nil
}

// AttachUSBRedir hot-plugs a loopback TCP `usb-redir` device onto QEMU's xhci.0
// bus. If `device_add` fails after `chardev-add`, the chardev is removed so no
// stale backend remains in QEMU.
func (c *Conn) AttachUSBRedir(chardevID, deviceID string, port int) error {
	if chardevID == "" || deviceID == "" {
		return errors.New("chardev ID and device ID are required")
	}
	if port <= 0 || port > 65535 {
		return fmt.Errorf("invalid loopback port %d", port)
	}
	chardevArgs := map[string]any{
		"id": chardevID,
		"backend": map[string]any{
			"type": "socket",
			"data": map[string]any{
				"addr": map[string]any{
					"type": "inet",
					"data": map[string]any{
						"host": "127.0.0.1",
						"port": strconv.Itoa(port),
					},
				},
				"server": false,
			},
		},
	}
	if err := c.Execute("chardev-add", chardevArgs); err != nil {
		return fmt.Errorf("chardev-add %s: %w", chardevID, err)
	}
	devArgs := map[string]any{
		"driver":  "usb-redir",
		"id":      deviceID,
		"chardev": chardevID,
		"bus":     "xhci.0",
	}
	if err := c.Execute("device_add", devArgs); err != nil {
		_ = c.Execute("chardev-remove", map[string]any{"id": chardevID})
		return fmt.Errorf("device_add %s: %w", deviceID, err)
	}
	return nil
}

// DetachUSBRedir removes a hot-plugged `usb-redir` device and its backing chardev.
// Because `device_del` completes asynchronously in QEMU, DetachUSBRedir polls
// `/machine/peripheral` until the device disappears and retries `chardev-remove`
// on transient "in use" errors before returning.
func (c *Conn) DetachUSBRedir(chardevID, deviceID string) error {
	deadline := time.Now().Add(usbRedirDetachMaxWait)
	var errs []error
	if deviceID != "" {
		if err := c.Execute("device_del", map[string]any{"id": deviceID}); err != nil {
			if !isUSBRedirNotFoundError(err) {
				errs = append(errs, fmt.Errorf("device_del %s: %w", deviceID, err))
			}
		} else {
			c.waitPeripheralRemoved(deviceID, deadline)
		}
	}
	if chardevID != "" {
		if err := c.removeChardevWithRetry(chardevID, deadline); err != nil {
			errs = append(errs, fmt.Errorf("chardev-remove %s: %w", chardevID, err))
		}
	}
	return errors.Join(errs...)
}

func (c *Conn) waitPeripheralRemoved(deviceID string, deadline time.Time) {
	delay := usbRedirDetachPollInterval
	if delay <= 0 {
		delay = time.Millisecond
	}
	for {
		present, err := c.hasPeripheral(deviceID)
		if err != nil || !present || time.Now().After(deadline) {
			return
		}
		time.Sleep(delay)
		if delay < 200*time.Millisecond {
			delay *= 2
			if delay > 200*time.Millisecond {
				delay = 200 * time.Millisecond
			}
		}
	}
}

func (c *Conn) hasPeripheral(deviceID string) (bool, error) {
	raw, err := c.Query("qom-list", map[string]any{"path": "/machine/peripheral"})
	if err != nil {
		return false, err
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return false, err
	}
	for _, it := range items {
		if it.Name == deviceID {
			return true, nil
		}
	}
	return false, nil
}

func (c *Conn) removeChardevWithRetry(chardevID string, deadline time.Time) error {
	delay := usbRedirDetachPollInterval
	if delay <= 0 {
		delay = time.Millisecond
	}
	for {
		err := c.Execute("chardev-remove", map[string]any{"id": chardevID})
		if err == nil || isUSBRedirNotFoundError(err) {
			return nil
		}
		if !isUSBRedirInUseError(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(delay)
		if delay < 200*time.Millisecond {
			delay *= 2
			if delay > 200*time.Millisecond {
				delay = 200 * time.Millisecond
			}
		}
	}
}

func isUSBRedirNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "cannot find")
}

func isUSBRedirInUseError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "in use") || strings.Contains(msg, "busy")
}
