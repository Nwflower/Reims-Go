package qmp

import (
	"context"
	"strconv"
	"strings"
	"time"
)

const usbRedirQMPTimeout = 5 * time.Second

// AttachUSBRedir hot-plugs a TCP client socket chardev (with nodelay=true) and
// a usb-redir device into QEMU. If device_add fails, it performs a best-effort
// chardev-remove rollback before returning the error.
func (c *Conn) AttachUSBRedir(ctx context.Context, chardevID, deviceID, host string, port int, bus string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	chardevArgs := map[string]any{
		"id": chardevID,
		"backend": map[string]any{
			"type": "socket",
			"data": map[string]any{
				"addr": map[string]any{
					"type": "inet",
					"data": map[string]any{
						"host": host,
						"port": strconv.Itoa(port),
					},
				},
				"server":  false,
				"nodelay": true,
			},
		},
	}
	if err := c.ExecuteContext(ctx, "chardev-add", chardevArgs, usbRedirQMPTimeout); err != nil {
		return err
	}
	devArgs := map[string]any{
		"driver":  "usb-redir",
		"id":      deviceID,
		"chardev": chardevID,
		"debug":   1,
		"streams": false,
	}
	if bus != "" {
		devArgs["bus"] = bus
	}
	if err := c.ExecuteContext(ctx, "device_add", devArgs, usbRedirQMPTimeout); err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usbRedirQMPTimeout)
		_ = c.ExecuteContext(rbCtx, "chardev-remove", map[string]any{"id": chardevID}, usbRedirQMPTimeout)
		cancel()
		return err
	}
	return nil
}

// DetachUSBRedir removes a hot-plugged usb-redir device and its socket chardev.
// Errors reporting "not found" are ignored because QEMU 11.1+ auto-removes the
// chardev after device_del.
func (c *Conn) DetachUSBRedir(ctx context.Context, chardevID, deviceID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if deviceID != "" {
		err := c.ExecuteContext(ctx, "device_del", map[string]any{"id": deviceID}, usbRedirQMPTimeout)
		if err != nil && !isNotFoundQMPErr(err) {
			return err
		}
	}
	if chardevID != "" {
		err := c.ExecuteContext(ctx, "chardev-remove", map[string]any{"id": chardevID}, usbRedirQMPTimeout)
		if err != nil && !isNotFoundQMPErr(err) {
			return err
		}
	}
	return nil
}

func isNotFoundQMPErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "not found")
}
