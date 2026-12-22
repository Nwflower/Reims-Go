package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	fastNATDetachMaxWait = 3 * time.Second
)

var fastNATDetachRetryInterval = 50 * time.Millisecond

// FastNATIDPrefix identifies hot-plugged fastnat QMP netdevs/devices so
// suspend guards and cleanup can recognize them reliably.
const FastNATIDPrefix = "reims_fastnat_"

// FastNATSpec describes a hot-plugged virtio-net-pci NIC backed by a fastnat
// AF_UNIX `-netdev stream` socket.
type FastNATSpec struct {
	NetdevID   string
	DeviceID   string
	SocketPath string
	MAC        string
	Bus        string // optional PCIe root port bus ID (required for hotplug on q35)
}

// AttachFastNAT hot-plugs a `stream` AF_UNIX netdev and a `virtio-net-pci`
// device into a running QEMU guest. If `device_add` fails, the created netdev
// is rolled back via `netdev_del`.
func AttachFastNAT(ctx context.Context, q Executor, spec FastNATSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(spec.NetdevID) == "" || strings.TrimSpace(spec.DeviceID) == "" {
		return errors.New("qmp: fastnat NetdevID and DeviceID are required")
	}
	if strings.TrimSpace(spec.SocketPath) == "" {
		return errors.New("qmp: fastnat SocketPath is required")
	}
	netdevArgs := map[string]any{
		"type":   "stream",
		"id":     spec.NetdevID,
		"server": false,
		"addr": map[string]any{
			"type": "unix",
			"path": spec.SocketPath,
		},
	}
	if err := q.Execute("netdev_add", netdevArgs); err != nil {
		return fmt.Errorf("qmp: netdev_add %s: %w", spec.NetdevID, err)
	}
	devArgs := map[string]any{
		"driver": "virtio-net-pci",
		"id":     spec.DeviceID,
		"netdev": spec.NetdevID,
	}
	if strings.TrimSpace(spec.MAC) != "" {
		devArgs["mac"] = strings.TrimSpace(spec.MAC)
	}
	if strings.TrimSpace(spec.Bus) != "" {
		devArgs["bus"] = strings.TrimSpace(spec.Bus)
	}
	if err := q.Execute("device_add", devArgs); err != nil {
		rollbackErr := q.Execute("netdev_del", map[string]any{"id": spec.NetdevID})
		return errors.Join(fmt.Errorf("qmp: device_add %s: %w", spec.DeviceID, err), rollbackErr)
	}
	return nil
}

// DetachFastNAT removes a previously hot-plugged fastnat NIC and its netdev.
// "not found" responses are ignored so cleanup is idempotent. Because PCI
// `device_del` completes asynchronously after guest ACPI/PCIe ACK, `netdev_del`
// retries on "in use" errors with bounded backoff until the device releases it
// or ctx expires.
func DetachFastNAT(ctx context.Context, q Executor, netdevID, deviceID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	if strings.TrimSpace(deviceID) != "" {
		if err := q.Execute("device_del", map[string]any{"id": deviceID}); err != nil && !isNotFoundError(err) {
			errs = append(errs, fmt.Errorf("qmp: device_del %s: %w", deviceID, err))
		}
	}
	if strings.TrimSpace(netdevID) != "" {
		if err := deleteNetdevWithRetry(ctx, q, netdevID); err != nil {
			errs = append(errs, fmt.Errorf("qmp: netdev_del %s: %w", netdevID, err))
		}
	}
	return errors.Join(errs...)
}

func deleteNetdevWithRetry(ctx context.Context, q Executor, netdevID string) error {
	deadline := time.Now().Add(fastNATDetachMaxWait)
	delay := fastNATDetachRetryInterval
	if delay <= 0 {
		delay = time.Millisecond
	}
	for {
		err := q.Execute("netdev_del", map[string]any{"id": netdevID})
		if err == nil || isNotFoundError(err) {
			return nil
		}
		if !isInUseError(err) || time.Now().After(deadline) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
		if delay < 250*time.Millisecond {
			delay *= 2
			if delay > 250*time.Millisecond {
				delay = 250 * time.Millisecond
			}
		}
	}
}

func isInUseError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "in use") || strings.Contains(msg, "busy")
}

// HasHotpluggedFastNAT reports whether QEMU currently has any hot-plugged
// fastnat netdev/device (`reims_fastnat_*`) attached.
func HasHotpluggedFastNAT(q *Conn) (bool, error) {
	raw, err := q.Query("human-monitor-command", map[string]any{"command-line": "info network"})
	if err != nil {
		return false, err
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, err
	}
	return strings.Contains(out, FastNATIDPrefix), nil
}

// HasHotpluggedFastNATAt connects to socketPath and checks for attached fastnat NICs.
func HasHotpluggedFastNATAt(ctx context.Context, socketPath string) (bool, error) {
	q, err := Dial(ctx, "unix", socketPath)
	if err != nil {
		return false, err
	}
	defer q.Close()
	return HasHotpluggedFastNAT(q)
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "cannot find")
}
