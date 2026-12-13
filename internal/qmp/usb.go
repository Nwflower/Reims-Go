package qmp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The guest's side of USB passthrough: a port on the VM's xHCI controller that a
// host device is given through. A port is QEMU's usb-redir device with a Unix
// domain socket behind it, to which the host's USB session connects and speaks
// the usbredir protocol for the device. The guest sees nothing on the port until
// a device is announced there, and sees an unplug when the device leaves or the
// connection closes.
//
// Ports are made while the VM runs, and only when a device is given: a VM that is
// given none starts and runs exactly as before. The socket is a file beside the
// VM's QMP socket, for the reason that one is a file: a listener on loopback TCP
// could be reached from inside the guest.
const (
	// USBPorts is how many USB devices one VM may take at once. The controller
	// has seven ports and the keyboard, the pointer and the Guest Tools install
	// disk hold three, so four are left for the person.
	USBPorts = 4

	usbRedirBus = "xhci.0"
)

// USBRedirChardev is the chardev label of one port.
func USBRedirChardev(port int) string { return fmt.Sprintf("reims-usbr%d", port) }

// USBRedirDevice is the usb-redir device's id on one port.
func USBRedirDevice(port int) string { return fmt.Sprintf("reims-usbd%d", port) }

// USBDiskNode is the block node reading the served disk.
func USBDiskNode(port int) string { return fmt.Sprintf("reims-diskn%d", port) }

// USBDiskDevice is the virtual USB disk's id on one port.
func USBDiskDevice(port int) string { return fmt.Sprintf("reims-diskd%d", port) }

// USBDiskSCSI is the SCSI disk's id on one virtual USB disk.
func USBDiskSCSI(port int) string { return fmt.Sprintf("reims-disks%d", port) }

// USBRedirSocketPath is the socket of a port of the VM in vmDir.
func USBRedirSocketPath(vmDir string, port int) string {
	return fmt.Sprintf("%s-usb%d.sock", strings.TrimSuffix(SocketPath(vmDir), ".sock"), port)
}

// USBRedirSupported reports whether the runtime's QEMU has the usb-redir device
// and an xHCI controller to put it on.
func (c *Conn) USBRedirSupported(ctx context.Context) bool {
	types, err := c.QOMListTypes(ctx)
	if err != nil {
		return false
	}
	return types["usb-redir"] && types["usb-bot"] && types["scsi-hd"]
}

// QOMListTypes lists the device types this QEMU can add.
func (c *Conn) QOMListTypes(ctx context.Context) (map[string]bool, error) {
	raw, err := c.QueryContext(ctx, "qom-list-types", map[string]any{"abstract": false}, 0)
	if err != nil {
		return nil, err
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item.Name] = true
	}
	return out, nil
}

// peripheralNames lists the devices in /machine/peripheral.
func (c *Conn) peripheralNames(ctx context.Context) (map[string]bool, error) {
	raw, err := c.QueryContext(ctx, "qom-list", map[string]any{"path": "/machine/peripheral"}, 0)
	if err != nil {
		return nil, err
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item.Name] = true
	}
	return out, nil
}

// chardevLabels lists the chardevs the VM has.
func (c *Conn) chardevLabels(ctx context.Context) (map[string]bool, error) {
	raw, err := c.QueryContext(ctx, "query-chardev", nil, 0)
	if err != nil {
		return nil, err
	}
	var items []struct {
		Label string `json:"label"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item.Label] = true
	}
	return out, nil
}

// OpenUSBRedirPort makes the port where the running VM does not have it yet, and
// returns its socket. The runtime must have QEMU's usb-redir device.
func (c *Conn) OpenUSBRedirPort(ctx context.Context, port int, socket string) error {
	if port < 0 || port >= USBPorts {
		return fmt.Errorf("USB port %d is out of range", port)
	}
	labels, err := c.chardevLabels(ctx)
	if err != nil {
		return err
	}
	listening := labels[USBRedirChardev(port)]
	if !listening {
		// A file a QEMU that was ended by force left under this name would keep
		// the new one from listening.
		_, err := c.QueryContext(ctx, "chardev-add", map[string]any{
			"id": USBRedirChardev(port),
			"backend": map[string]any{
				"type": "socket",
				"data": map[string]any{
					"addr":   map[string]any{"type": "unix", "data": map[string]any{"path": strings.ReplaceAll(socket, `\`, "/")}},
					"server": true,
					"wait":   false,
				},
			},
		}, 0)
		if err != nil {
			return err
		}
	}
	names, err := c.peripheralNames(ctx)
	if err != nil {
		return err
	}
	if names[USBRedirDevice(port)] {
		return nil
	}
	err = c.ExecuteContext(ctx, "device_add", map[string]any{
		"driver": "usb-redir", "id": USBRedirDevice(port),
		"chardev": USBRedirChardev(port), "bus": usbRedirBus,
	}, 0)
	if err != nil {
		// Do not leave a socket nobody serves behind.
		if !listening {
			_ = c.ExecuteContext(ctx, "chardev-remove", map[string]any{"id": USBRedirChardev(port)}, 0)
		}
		return err
	}
	return nil
}

// CloseUSBRedirPort removes the port: the guest sees an unplug where a device was
// on it. It is safe to call for a port that is not there. The device goes away a
// moment after QEMU is asked, so removing its socket is retried briefly.
func (c *Conn) CloseUSBRedirPort(ctx context.Context, port int) error {
	if port < 0 || port >= USBPorts {
		return fmt.Errorf("USB port %d is out of range", port)
	}
	_ = c.ExecuteContext(ctx, "device_del", map[string]any{"id": USBRedirDevice(port)}, 0)
	for i := 0; i < 20; i++ {
		labels, err := c.chardevLabels(ctx)
		if err != nil {
			return err
		}
		if !labels[USBRedirChardev(port)] {
			return nil
		}
		if err := c.ExecuteContext(ctx, "chardev-remove", map[string]any{"id": USBRedirChardev(port)}, 0); err == nil {
			return nil
		}
		// still held by the device that is going away
		if err := sleepCtx(ctx, 200); err != nil {
			return err
		}
	}
	return fmt.Errorf("the USB port is still in use by the VM")
}

// USBRedirPortsOpened lists the ports the running VM has now.
func (c *Conn) USBRedirPortsOpened(ctx context.Context) ([]int, error) {
	names, err := c.peripheralNames(ctx)
	if err != nil {
		return nil, err
	}
	var out []int
	for port := 0; port < USBPorts; port++ {
		if names[USBRedirDevice(port)] {
			out = append(out, port)
		}
	}
	return out, nil
}

// USBDiskLook is what the guest's virtual USB disk says it is, and how it is laid
// out.
type USBDiskLook struct {
	// SectorSize is the host disk's logical sector size, which the guest must see
	// too: a partition table the guest writes counts in it.
	SectorSize int
	ReadOnly   bool
	Removable  bool
	Vendor     string
	Product    string
}

// USBDiskKind is the virtual USB disk: usb-bot (bulk-only transport) with a
// scsi-hd on it. usb-uas is the faster one, but QEMU's usb-uas does not finish
// its abort and reset handling (a FIXME in hw/usb/dev-uas.c): with a slow USB
// stick behind it macOS aborted a command and QEMU stopped on an assertion in
// hw/usb/core.c, taking the VM with it.
const USBDiskKind = "usb-bot"

// ErrUSBDiskUnsupported says the runtime has no virtual USB disk of the kind
// asked for.
var ErrUSBDiskUnsupported = fmt.Errorf("the runtime has no virtual USB disk")

// PlugUSBDisk gives the running VM the disk served at the socket, on the given
// port (shared with the usb-redir ports).
func (c *Conn) PlugUSBDisk(ctx context.Context, port int, socket string, look USBDiskLook) error {
	if port < 0 || port >= USBPorts {
		return fmt.Errorf("USB port %d is out of range", port)
	}
	// Only device types are asked about here: "nbd" is the name of a block
	// driver, which blockdev-add resolves on its own, and qom-list-types lists
	// no block driver at all. Asking about it there made every disk look
	// unsupported on a QEMU that has it.
	types, err := c.QOMListTypes(ctx)
	if err != nil {
		return err
	}
	if !types[USBDiskKind] || !types["scsi-hd"] {
		return ErrUSBDiskUnsupported
	}
	node := map[string]any{
		"driver": "nbd", "node-name": USBDiskNode(port), "read-only": look.ReadOnly,
		// A block node's server is a SocketAddress, whose fields sit beside its
		// type. The chardev above takes a SocketAddressLegacy, whose fields sit
		// under "data" instead; asking for the wrong one answers
		// "Parameter 'server.path' is missing".
		"server": map[string]any{"type": "unix", "path": strings.ReplaceAll(socket, `\`, "/")},
		"export": "disk",
	}
	if err := c.ExecuteContext(ctx, "blockdev-add", node, 0); err != nil {
		// The node is the only part that depends on the runtime's block
		// drivers, so a refusal here is what "no virtual USB disk" really means.
		if isUnsupportedBlockDriver(err) {
			return fmt.Errorf("%w: %v", ErrUSBDiskUnsupported, err)
		}
		return fmt.Errorf("the disk cannot be read by the VM: %w", err)
	}
	plugged := false
	defer func() {
		if !plugged {
			_ = c.UnplugUSBDisk(context.Background(), port)
		}
	}()
	if err := c.ExecuteContext(ctx, "device_add", map[string]any{
		"driver": USBDiskKind, "id": USBDiskDevice(port), "bus": usbRedirBus, "attached": false,
	}, 0); err != nil {
		return err
	}
	if err := c.ExecuteContext(ctx, "device_add", map[string]any{
		"driver": "scsi-hd", "id": USBDiskSCSI(port), "bus": USBDiskDevice(port) + ".0",
		"drive": USBDiskNode(port), "logical_block_size": look.SectorSize,
		"physical_block_size": look.SectorSize, "removable": look.Removable,
		"vendor": clip(look.Vendor, 8, "Reims"), "product": clip(look.Product, 16, "USB disk"),
	}, 0); err != nil {
		return err
	}
	if err := c.ExecuteContext(ctx, "qom-set", map[string]any{
		"path": "/machine/peripheral/" + USBDiskDevice(port), "property": "attached", "value": true,
	}, 0); err != nil {
		return err
	}
	plugged = true
	return nil
}

// UnplugUSBDisk takes the disk away from the running VM and lets go of the
// helper's socket. It is safe to call when nothing is plugged in.
func (c *Conn) UnplugUSBDisk(ctx context.Context, port int) error {
	if port < 0 || port >= USBPorts {
		return fmt.Errorf("USB port %d is out of range", port)
	}
	_ = c.ExecuteContext(ctx, "device_del", map[string]any{"id": USBDiskDevice(port)}, 0)
	// The device goes a moment after it is asked to; the node is in use until then.
	for i := 0; i < 50; i++ {
		names, err := c.peripheralNames(ctx)
		if err != nil || !names[USBDiskDevice(port)] {
			break
		}
		if err := sleepCtx(ctx, 100); err != nil {
			return err
		}
	}
	for i := 0; i < 30; i++ {
		err := c.ExecuteContext(ctx, "blockdev-del", map[string]any{"node-name": USBDiskNode(port)}, 0)
		if err == nil {
			return nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "in use") {
			return nil // no such node
		}
		if err := sleepCtx(ctx, 200); err != nil {
			return err
		}
	}
	return fmt.Errorf("the disk is still in use by the VM")
}

// isUnsupportedBlockDriver tells a QEMU built without the nbd block driver
// apart from a node that was refused for another reason, such as a bad
// parameter. QEMU answers the first with "Unknown driver 'nbd'".
func isUnsupportedBlockDriver(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "unknown driver") ||
		strings.Contains(text, "driver 'nbd'") ||
		strings.Contains(text, "driver \"nbd\"")
}

// clip keeps a SCSI inquiry field printable ASCII, at most the field's length.
func clip(text string, length int, fallback string) string {
	var b strings.Builder
	for _, r := range text {
		if r >= ' ' && r <= '~' {
			b.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		clean = fallback
	}
	if len(clean) > length {
		clean = strings.TrimSpace(clean[:length])
	}
	return clean
}

// sleepCtx waits, unless the context ends first.
func sleepCtx(ctx context.Context, ms int) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
