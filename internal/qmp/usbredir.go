package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// FIDODeviceIDPrefix is the QEMU peripheral ID prefix used for hot-plugged
// FIDO2 usb-redir devices.
const FIDODeviceIDPrefix = "reims_fido_"

// HasHotpluggedFIDOAt checks whether the QEMU instance at sockPath currently
// has any hot-plugged FIDO2 usb-redir device attached under /machine/peripheral.
func HasHotpluggedFIDOAt(ctx context.Context, sockPath string) (bool, error) {
	conn, err := Dial(ctx, "unix", sockPath)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	return conn.HasHotpluggedFIDO()
}

// HasHotpluggedFIDO reports whether any hot-plugged FIDO2 usb-redir device is
// currently attached to the VM.
func (c *Conn) HasHotpluggedFIDO() (bool, error) {
	raw, err := c.Query("qom-list", map[string]any{"path": "/machine/peripheral"})
	if err != nil {
		return false, err
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return false, fmt.Errorf("decode qom-list: %w", err)
	}
	for _, it := range items {
		if strings.HasPrefix(it.Name, FIDODeviceIDPrefix) {
			return true, nil
		}
	}
	return false, nil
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
func (c *Conn) DetachUSBRedir(chardevID, deviceID string) error {
	var errs []error
	if deviceID != "" {
		if err := c.Execute("device_del", map[string]any{"id": deviceID}); err != nil {
			errs = append(errs, fmt.Errorf("device_del %s: %w", deviceID, err))
		}
	}
	if chardevID != "" {
		if err := c.Execute("chardev-remove", map[string]any{"id": chardevID}); err != nil {
			// QEMU may automatically tear down the chardev when device_del completes.
			if !strings.Contains(strings.ToLower(err.Error()), "not found") {
				errs = append(errs, fmt.Errorf("chardev-remove %s: %w", chardevID, err))
			}
		}
	}
	return errors.Join(errs...)
}
