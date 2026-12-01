package app

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

func selectPacketUplink(report networkbridge.Report, guid string, prefer bool) (networkbridge.Adapter, bool, error) {
	var selected networkbridge.Adapter
	hasBridge := false
	for _, adapter := range report.Adapters {
		if adapterGUIDKey(adapter.GUID) == adapterGUIDKey(guid) {
			selected = adapter
		}
		hasBridge = hasBridge || adapter.Bridge
	}
	if !selected.Physical || selected.Status != "Up" {
		return selected, false, networkmsg.Error("physical_uplink_select", nil)
	}
	return selected, prefer || selected.Wireless || (!selected.Bridged && hasBridge), nil
}

func (a *App) ensurePacketBridge(name string, adapter networkbridge.Adapter, mac string, port int) (*packetbridge.Bridge, error) {
	a.packetMu.Lock()
	defer a.packetMu.Unlock()
	if a.packetBridges == nil {
		a.packetBridges = map[string]*packetbridge.Bridge{}
	}
	if existing := a.packetBridges[name]; existing != nil {
		cfg := existing.Config()
		if strings.EqualFold(cfg.AdapterGUID, adapter.GUID) && cfg.GuestMAC == mac && cfg.Port == port {
			return existing, nil
		}
		existing.Close()
		delete(a.packetBridges, name)
	}
	bridge, err := packetbridge.Open(packetbridge.Config{AdapterGUID: adapter.GUID, AdapterIndex: adapter.Index, GuestMAC: mac, Port: port})
	if err != nil {
		return nil, err
	}
	a.packetBridges[name] = bridge
	return bridge, nil
}

func (a *App) stopPacketBridge(name string) {
	a.packetMu.Lock()
	bridge := a.packetBridges[name]
	delete(a.packetBridges, name)
	a.packetMu.Unlock()
	if bridge != nil {
		bridge.Close()
	}
}
func (a *App) closePacketBridges() {
	a.packetMu.Lock()
	bridges := a.packetBridges
	a.packetBridges = nil
	a.packetMu.Unlock()
	for _, bridge := range bridges {
		bridge.Close()
	}
}

func (a *App) preparePacketNetwork(ctx context.Context, c *reims.Client, d reims.VMDetail, record networkRecord) error {
	if record.Pending || record.Backend != "packet" || record.PacketPort != reims.PacketBridgePort(d.ExtraArgs) {
		return networkmsg.Error("packet_pending", nil)
	}
	report, err := networkbridge.Inspect(ctx, "", 0)
	if err != nil {
		return err
	}
	adapter, _, err := selectPacketUplink(report, record.UplinkGUID, true)
	if err != nil {
		return err
	}
	if adapter.Bridged {
		return networkmsg.Error("packet_native_busy", nil)
	}
	command, err := c.CommandText(ctx, d.Name)
	if err != nil {
		return err
	}
	mac, err := reims.MainNetworkMAC(command)
	if err != nil {
		return err
	}
	_, err = a.ensurePacketBridge(d.Name, adapter, mac, record.PacketPort)
	return err
}

func (a *App) registerExistingPacketBridges(ctx context.Context) {
	c, err := a.client()
	if err != nil {
		return
	}
	vms, err := c.List(ctx)
	if err != nil {
		return
	}
	for _, vm := range vms {
		if vm.State != "running" {
			continue
		}
		detail, err := c.Show(ctx, vm.Name)
		if err != nil || reims.PacketBridgePort(detail.ExtraArgs) == 0 {
			continue
		}
		record, err := readNetworkRecord(detail.Directory)
		if err == nil {
			err = a.preparePacketNetwork(ctx, c, detail, record)
		}
		if err != nil {
			a.emitLog(vm.Name, networkmsg.Text(a.locale(), "log.packet_restore_failed")+" "+networkmsg.Localize(err, a.locale()).Error())
		}
	}
}

// 独立出口不修改 Windows 网桥；跨后端切换仍在宿主准备成功后才提交虚拟机配置。
func (a *App) applyIndependentNetwork(ctx context.Context, c *reims.Client, d reims.VMDetail, mode string, selected networkbridge.Adapter, targetPacket bool, previous networkRecord) (VMNetworkSettings, error) {
	oldPacket := reims.PacketBridgePort(d.ExtraArgs) > 0
	oldNative := d.NetworkMode == "bridge" && !oldPacket
	oldUplink := previous.UplinkGUID
	if previous.Pending && previous.PreviousUplinkGUID != "" {
		oldUplink = previous.PreviousUplinkGUID
	}
	if oldNative {
		report, err := networkbridge.Inspect(ctx, d.BridgeTap, 0)
		if err != nil {
			return VMNetworkSettings{}, err
		}
		if report.UplinkGUID != "" {
			oldUplink = report.UplinkGUID
		}
	}
	request, _, err := a.networkRequest(ctx, c, d)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	nativeTap := previous.TapName
	if nativeTap == "" {
		nativeTap = networkbridge.TapName(d.Directory)
	}
	if oldNative {
		nativeTap = d.BridgeTap
	}
	request.TapName = nativeTap
	request.KnownTaps = append(request.KnownTaps, nativeTap)
	record := networkRecord{Version: 1, TapName: nativeTap, UplinkGUID: selected.GUID, Pending: true, HostActive: mode == "bridge", PreviousNetwork: d.Network, PreviousExtra: d.ExtraArgs, PreviousUplinkGUID: oldUplink}
	if record.UplinkGUID == "" {
		record.UplinkGUID = oldUplink
	}
	if mode == "bridge" && targetPacket {
		if err := a.ensureNpcap(ctx, c, d.Directory); err != nil {
			return VMNetworkSettings{}, err
		}
		record.Backend = "packet"
		if oldPacket && strings.EqualFold(record.UplinkGUID, previous.UplinkGUID) {
			record.PacketPort = previous.PacketPort
		} else {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				return VMNetworkSettings{}, err
			}
			record.PacketPort = listener.Addr().(*net.TCPAddr).Port
			listener.Close()
		}
	}
	if err := saveNetworkRecord(d.Directory, record); err != nil {
		return VMNetworkSettings{}, err
	}
	restoreRecord := func() error {
		if previous.Version == 0 {
			return os.Remove(filepath.Join(d.Directory, networkRecordFile))
		}
		return saveNetworkRecord(d.Directory, previous)
	}
	command, err := c.CommandText(ctx, d.Name)
	if err == nil && mode == "bridge" && d.NetworkMode == "off" {
		on := true
		err = c.Set(ctx, reims.SetOpts{Name: d.Name, Network: &on}, io.Discard, io.Discard)
		if err == nil {
			command, err = c.CommandText(ctx, d.Name)
		}
		if restoreErr := c.Set(ctx, reims.SetOpts{Name: d.Name, Network: &d.Network, ExtraArgs: &d.ExtraArgs}, io.Discard, io.Discard); restoreErr != nil {
			return VMNetworkSettings{}, errors.Join(err, restoreErr)
		}
	}
	if err != nil {
		_ = restoreRecord()
		return VMNetworkSettings{}, err
	}
	var extra string
	if mode == "bridge" && targetPacket {
		extra, err = reims.BuildPacketBridgeExtra(d.ExtraArgs, command, record.PacketPort)
	} else {
		extra, err = reims.BuildNetworkExtra(d.ExtraArgs, command, mode, nativeTap)
	}
	if err != nil {
		_ = restoreRecord()
		return VMNetworkSettings{}, err
	}
	mac := ""
	if mode == "bridge" || oldPacket {
		mac, err = reims.MainNetworkMAC(command)
		if err != nil {
			_ = restoreRecord()
			return VMNetworkSettings{}, err
		}
	}
	network := mode == "nat"
	nativeTouched := false
	rollbackHost := func() error {
		a.stopPacketBridge(d.Name)
		if oldNative && nativeTouched {
			request.Action = "ensure"
			request.UplinkGUID = oldUplink
			_, err := networkbridge.Apply(ctx, request)
			return err
		}
		if !oldNative && nativeTouched {
			request.Action = "release"
			request.KeepTap = true
			if _, err := networkbridge.Apply(ctx, request); err != nil {
				return err
			}
		}
		if oldPacket {
			report, err := networkbridge.Inspect(ctx, "", 0)
			if err != nil {
				return err
			}
			adapter, _, err := selectPacketUplink(report, oldUplink, true)
			if err != nil {
				return err
			}
			_, err = a.ensurePacketBridge(d.Name, adapter, mac, previous.PacketPort)
			return err
		}
		return nil
	}
	restored, err := runNetworkTransaction(networkTransaction{
		prepareHost: func() error {
			a.stopPacketBridge(d.Name)
			if oldNative {
				request.Action = "release"
				request.KeepTap = true
				nativeTouched = true
				if _, err := networkbridge.Apply(ctx, request); err != nil {
					return err
				}
			}
			if mode != "bridge" {
				return nil
			}
			if targetPacket {
				_, err := a.ensurePacketBridge(d.Name, selected, mac, record.PacketPort)
				return err
			}
			request.Action = "ensure"
			request.UplinkGUID = selected.GUID
			global, err := networkbridge.Inspect(ctx, "", 0)
			if err != nil {
				return err
			}
			found := false
			for _, adapter := range global.Adapters {
				found = found || (adapter.Tap && adapter.Name == nativeTap)
			}
			if !found {
				a.mu.Lock()
				cache := filepath.Join(a.cfg.DataRoot, "cache")
				a.mu.Unlock()
				request.DriverDir, err = networkbridge.PrepareDriver(ctx, cache)
				if err != nil {
					return err
				}
			}
			nativeTouched = true
			_, err = networkbridge.Apply(ctx, request)
			return err
		},
		commitConfig: func() error {
			if err := c.Set(ctx, reims.SetOpts{Name: d.Name, Network: &network, ExtraArgs: &extra}, io.Discard, io.Discard); err != nil {
				return err
			}
			generated, err := c.CommandText(ctx, d.Name)
			if err != nil {
				return err
			}
			verifyTap := nativeTap
			if targetPacket {
				verifyTap = ""
			}
			if err := reims.VerifyNetworkCommand(generated, mode, verifyTap); err != nil {
				return err
			}
			record.Pending = false
			return saveNetworkRecord(d.Directory, record)
		},
		rollbackConfig: func() error {
			return c.Set(ctx, reims.SetOpts{Name: d.Name, Network: &d.Network, ExtraArgs: &d.ExtraArgs}, io.Discard, io.Discard)
		},
		rollbackHost: rollbackHost,
	})
	if err != nil {
		if restored {
			if recordErr := restoreRecord(); recordErr != nil {
				return VMNetworkSettings{}, errors.Join(err, recordErr)
			}
		}
		return VMNetworkSettings{}, err
	}
	if mode != "bridge" {
		a.mu.Lock()
		srv := a.guestTools
		a.mu.Unlock()
		if srv != nil {
			srv.StopManagementNetwork(d.Name)
		}
	}
	a.emitLog(d.Name, networkmsg.Text(a.locale(), "log.mode_applied", "mode", networkmsg.Text(a.locale(), "mode."+mode)))
	settings, refreshErr := a.GetVMNetworkSettings(d.Name)
	if refreshErr != nil {
		a.emitLog(d.Name, networkmsg.Text(a.locale(), "log.refresh_failed"))
		return VMNetworkSettings{Mode: mode, UplinkGUID: record.UplinkGUID, Backend: record.Backend, Ready: true}, nil
	}
	return settings, nil
}
