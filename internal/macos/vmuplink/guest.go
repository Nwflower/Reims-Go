package vmuplink

import (
	"context"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// Inventory reads the VMs of the active runtime.
type Inventory interface {
	List(ctx context.Context) ([]reims.VMListItem, error)
	Show(ctx context.Context, name string) (reims.VMDetail, error)
}

// Guest gives the host's uplink service the macOS side of a running VM: its
// channel, its record and its network card. Its methods use only plain values,
// so the service never depends on macOS code.
type Guest struct {
	Inventory func() (Inventory, error)
	TmpDir    func() string
}

func (g Guest) show(ctx context.Context, name string) (reims.VMDetail, error) {
	inv, err := g.Inventory()
	if err != nil {
		return reims.VMDetail{}, err
	}
	return inv.Show(ctx, name)
}

// RecordedProvider is the plugin uplink a record names, or "".
func RecordedProvider(record reims.NetworkRecord) string {
	if record.Corrupt || record.Mode != "provider" {
		return ""
	}
	return record.Provider
}

// Recorded is the provider the VM's record names; "" for a VM that does not
// exist yet or uses another network.
func (g Guest) Recorded(ctx context.Context, name string) string {
	d, err := g.show(ctx, name)
	if err != nil || d.Directory == "" {
		return ""
	}
	record, err := reims.ReadNetworkRecord(d.Directory)
	if err != nil {
		return ""
	}
	return RecordedProvider(record)
}

// Running lists the running VMs whose only network is a plugin uplink.
func (g Guest) Running(ctx context.Context) ([]string, error) {
	inv, err := g.Inventory()
	if err != nil {
		return nil, err
	}
	vms, err := inv.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, item := range vms {
		if item.State != "running" {
			continue
		}
		if d, err := inv.Show(ctx, item.Name); err == nil && d.NetworkMode == "provider" {
			out = append(out, item.Name)
		}
	}
	return out, nil
}

// Channel reads a running VM's sealed channel and record. provider is "" for a
// VM that left provider mode or has an unfinished record.
func (g Guest) Channel(ctx context.Context, name string) (provider, socket, mac string, held bool, err error) {
	d, err := g.show(ctx, name)
	if err != nil {
		return "", "", "", false, err
	}
	record, err := reims.ReadNetworkRecord(d.Directory)
	if err != nil || record.Pending || RecordedProvider(record) == "" {
		return "", "", "", false, err
	}
	socket, mac, err = Channel(d, g.TmpDir(), true)
	return record.Provider, socket, mac, record.Held, err
}

// Link is where the VM's network card link is set.
func (g Guest) Link(ctx context.Context, name string) (qmp.SocketLocation, string, error) {
	d, err := g.show(ctx, name)
	if err != nil {
		return qmp.SocketLocation{}, "", err
	}
	return d.ControlSocket(g.TmpDir()), reims.PacketBridgeID, nil
}

// Record saves the VM's uplink intent. held keeps a failed switch offline.
func (g Guest) Record(ctx context.Context, name, provider string, held bool) error {
	d, err := g.show(ctx, name)
	if err != nil {
		return err
	}
	return reims.SaveNetworkRecord(d.Directory, reims.NetworkRecord{Version: 1, Mode: "provider", Provider: provider, Held: held})
}
