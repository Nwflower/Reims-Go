package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	usbRedirQMPTimeout      = 5 * time.Second
	usbRedirDetachPollLimit = 2 * time.Second
)

// USBRedirSpec describes a hot-plugged QEMU `usb-redir` device and its backing
// socket chardev. Both TCP loopback (`Host`/`Port`) and AF_UNIX (`SocketPath`)
// backends are supported so FIDO2 (#395) and UVC webcam (#399) consumers share
// one contract.
type USBRedirSpec struct {
	ChardevID  string
	DeviceID   string
	Host       string // defaults to "127.0.0.1" when SocketPath is empty
	Port       int
	SocketPath string // when set, uses AF_UNIX socket instead of inet Host/Port
	Bus        string // optional USB bus (e.g. "xhci.0")
	Debug      int    // optional QEMU usb-redir debug level (>0)
	Streams    *bool  // optional QEMU usb-redir streams flag
}

// DialVerified connects to the QMP endpoint and runs VMEndpoint.Verify so
// callers confirm the peer belongs to the target QEMU VM before attaching or
// detaching USB redirection devices.
func (e VMEndpoint) DialVerified(ctx context.Context) (*Conn, error) {
	if e.Verify == nil {
		return nil, errors.New("qmp: VMEndpoint.Verify is required for USB redirection")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return e.dial(ctx, usbRedirQMPTimeout)
}

// SupportsUSBRedir probes the running QEMU instance for the `usb-redir` USB
// device type so older runtimes without libusbredir degrade cleanly.
func (c *Conn) SupportsUSBRedir(ctx context.Context) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := c.QueryContext(ctx, "qom-list-types", map[string]any{"implements": "usb-device"}, usbRedirQMPTimeout)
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

// AttachUSBRedir hot-plugs a socket chardev (nodelay=true for TCP, server=false)
// and a `usb-redir` device into QEMU. Callers operating on a running VM must
// hold `startprep.LockVM` so attach/detach cannot race with suspend.
//
// If QEMU returns an error from `device_add`, AttachUSBRedir rolls back the
// chardev via `chardev-remove`. If `device_add` fails due to cancellation,
// timeout, or transport disconnect (which closes the QMP connection), the
// caller must re-dial with `DialVerified` and call `DetachUSBRedir` to clean up.
func (c *Conn) AttachUSBRedir(ctx context.Context, spec USBRedirSpec) error {
	if ctx == nil {
		ctx = context.Background()
	}
	chardevID := strings.TrimSpace(spec.ChardevID)
	deviceID := strings.TrimSpace(spec.DeviceID)
	if chardevID == "" || deviceID == "" {
		return errors.New("qmp: usb-redir chardev ID and device ID are required")
	}

	sockData, err := buildUSBRedirSocketData(spec)
	if err != nil {
		return err
	}
	chardevArgs := map[string]any{
		"id": chardevID,
		"backend": map[string]any{
			"type": "socket",
			"data": sockData,
		},
	}
	if err := c.ExecuteContext(ctx, "chardev-add", chardevArgs, usbRedirQMPTimeout); err != nil {
		return fmt.Errorf("chardev-add %s: %w", chardevID, err)
	}

	devArgs := map[string]any{
		"driver":  "usb-redir",
		"id":      deviceID,
		"chardev": chardevID,
	}
	if bus := strings.TrimSpace(spec.Bus); bus != "" {
		devArgs["bus"] = bus
	}
	if spec.Debug > 0 {
		devArgs["debug"] = spec.Debug
	}
	if spec.Streams != nil {
		devArgs["streams"] = *spec.Streams
	}
	if err := c.ExecuteContext(ctx, "device_add", devArgs, usbRedirQMPTimeout); err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usbRedirQMPTimeout)
		rbErr := c.removeChardevWithRetry(rbCtx, chardevID)
		cancel()
		return errors.Join(fmt.Errorf("device_add %s: %w", deviceID, err), rbErr)
	}
	return nil
}

func buildUSBRedirSocketData(spec USBRedirSpec) (map[string]any, error) {
	if sockPath := strings.TrimSpace(spec.SocketPath); sockPath != "" {
		return map[string]any{
			"addr": map[string]any{
				"type": "unix",
				"data": map[string]any{
					"path": sockPath,
				},
			},
			"server": false,
		}, nil
	}
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("qmp: usb-redir host %q must be a loopback IP", host)
	}
	if spec.Port <= 0 || spec.Port > 65535 {
		return nil, fmt.Errorf("qmp: invalid usb-redir port %d", spec.Port)
	}
	return map[string]any{
		"addr": map[string]any{
			"type": "inet",
			"data": map[string]any{
				"host": host,
				"port": strconv.Itoa(spec.Port),
			},
		},
		"server":  false,
		"nodelay": true,
	}, nil
}

// DetachUSBRedir removes a `usb-redir` device and its backing chardev. Callers
// operating on a running VM must hold `startprep.LockVM`. "not found" errors
// are ignored for idempotency because QEMU may auto-remove the chardev after
// `device_del`, and busy chardevs are retried with bounded backoff while device
// removal completes.
func (c *Conn) DetachUSBRedir(ctx context.Context, chardevID, deviceID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	deviceID = strings.TrimSpace(deviceID)
	chardevID = strings.TrimSpace(chardevID)

	if deviceID != "" {
		err := c.ExecuteContext(ctx, "device_del", map[string]any{"id": deviceID}, usbRedirQMPTimeout)
		if err != nil && !isNotFoundUSBRedirErr(err) {
			errs = append(errs, fmt.Errorf("device_del %s: %w", deviceID, err))
		} else if werr := c.waitPeripheralRemoved(ctx, deviceID); werr != nil {
			errs = append(errs, werr)
		}
	}
	if chardevID != "" {
		if err := c.removeChardevWithRetry(ctx, chardevID); err != nil {
			errs = append(errs, fmt.Errorf("chardev-remove %s: %w", chardevID, err))
		}
	}
	return errors.Join(errs...)
}

func (c *Conn) waitPeripheralRemoved(ctx context.Context, deviceID string) error {
	deadline := time.Now().Add(usbRedirDetachPollLimit)
	for {
		ids, err := c.listUSBRedirInContainer(ctx, "/machine/peripheral", "")
		if err != nil {
			return fmt.Errorf("wait device_del %s: %w", deviceID, err)
		}
		found := false
		for _, id := range ids {
			if id == deviceID {
				found = true
				break
			}
		}
		if !found {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out waiting for usb-redir device %s to be removed", deviceID)
		}
		t := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (c *Conn) removeChardevWithRetry(ctx context.Context, chardevID string) error {
	backoffs := [...]time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		150 * time.Millisecond,
		200 * time.Millisecond,
		250 * time.Millisecond,
	}
	for attempt := 0; ; attempt++ {
		err := c.ExecuteContext(ctx, "chardev-remove", map[string]any{"id": chardevID}, usbRedirQMPTimeout)
		if err == nil || isNotFoundUSBRedirErr(err) {
			return nil
		}
		if !isBusyUSBRedirErr(err) || attempt >= len(backoffs) {
			return err
		}
		t := time.NewTimer(backoffs[attempt])
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// ListUSBRedirDevices returns the peripheral names of all attached
// `child<usb-redir>` devices under `/machine/peripheral` whose names start with
// prefix (an empty prefix matches all named `usb-redir` devices, including
// those configured via startup arguments, as well as anonymous devices under
// `/machine/peripheral-anon`).
func (c *Conn) ListUSBRedirDevices(ctx context.Context, prefix string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := c.listUSBRedirInContainer(ctx, "/machine/peripheral", prefix)
	if err != nil {
		return nil, err
	}
	if prefix == "" {
		anon, anonErr := c.listUSBRedirInContainer(ctx, "/machine/peripheral-anon", "")
		if anonErr == nil {
			out = append(out, anon...)
		} else if !isNotFoundUSBRedirErr(anonErr) {
			return nil, anonErr
		}
	}
	return out, nil
}

func (c *Conn) listUSBRedirInContainer(ctx context.Context, container, prefix string) ([]string, error) {
	raw, err := c.QueryContext(ctx, "qom-list", map[string]any{"path": container}, usbRedirQMPTimeout)
	if err != nil {
		return nil, err
	}
	var items []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode qom-list %s: %w", container, err)
	}
	var out []string
	for _, it := range items {
		if it.Type != "child<usb-redir>" {
			continue
		}
		if prefix == "" || strings.HasPrefix(it.Name, prefix) {
			out = append(out, it.Name)
		}
	}
	return out, nil
}

// HasUSBRedirDevices reports whether any `usb-redir` device matching prefix is
// currently attached to the VM.
func (c *Conn) HasUSBRedirDevices(ctx context.Context, prefix string) (bool, error) {
	ids, err := c.ListUSBRedirDevices(ctx, prefix)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// HasUSBRedirDevicesAt connects to the verified QMP endpoint and checks for any
// attached `usb-redir` devices matching prefix.
func HasUSBRedirDevicesAt(ctx context.Context, ep VMEndpoint, prefix string) (bool, error) {
	c, err := ep.DialVerified(ctx)
	if err != nil {
		return false, err
	}
	defer c.Close()
	return c.HasUSBRedirDevices(ctx, prefix)
}

// IsChardevConnected reports whether chardevID currently exists in QEMU and has
// an active peer connection (i.e. not `disconnected:`). Consumers can use this
// before cleanup to avoid interrupting another active session. Note that while
// a VM is paused, QEMU may continue reporting `true` until execution resumes.
func (c *Conn) IsChardevConnected(ctx context.Context, chardevID string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	chardevID = strings.TrimSpace(chardevID)
	if chardevID == "" {
		return false, errors.New("qmp: chardev ID is required")
	}
	raw, err := c.QueryContext(ctx, "query-chardev", nil, usbRedirQMPTimeout)
	if err != nil {
		return false, err
	}
	var devs []struct {
		Label    string `json:"label"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(raw, &devs); err != nil {
		return false, fmt.Errorf("decode query-chardev: %w", err)
	}
	for _, d := range devs {
		if d.Label == chardevID {
			return !strings.HasPrefix(d.Filename, "disconnected:"), nil
		}
	}
	return false, nil
}

func isNotFoundUSBRedirErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "not found") || strings.Contains(low, "cannot find")
}

func isBusyUSBRedirErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "is busy") || strings.Contains(low, "in use")
}
