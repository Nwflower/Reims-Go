package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type VMNetworkSettings struct {
	Backend         string           `json:"backend"`
	Adapters        []NetworkAdapter `json:"adapters"`
	BridgeGUID      string           `json:"bridge_guid"`
	BridgeName      string           `json:"bridge_name"`
	UplinkGUID      string           `json:"uplink_guid"`
	TapName         string           `json:"tap_name"`
	Ready           bool             `json:"ready"`
	LiveBackend     string           `json:"live_backend"`
	Problem         string           `json:"problem"`
	Managed         bool             `json:"managed"`
	RecoveryPending bool             `json:"recovery_pending"`
	Notes           []string         `json:"notes"`
	Mode            string           `json:"mode"`
	Running         bool             `json:"running"`
}

type NetworkAdapter networkbridge.Adapter

func (a *App) ListNetworkAdapters() (result []NetworkAdapter, err error) {
	defer a.localizeNetworkError(&err)
	ctx, cancel := context.WithTimeout(a.baseCtx(), 20*time.Second)
	defer cancel()
	report, err := networkbridge.Inspect(ctx, "", 0)
	if err != nil {
		return nil, err
	}
	var adapters []NetworkAdapter
	for _, adapter := range report.Adapters {
		if adapter.Physical {
			adapters = append(adapters, NetworkAdapter(adapter))
		}
	}
	return adapters, nil
}

// 本地恢复文件可能包含自定义设备身份，只存虚拟机目录且不写日志。
type networkRecord struct {
	Backend            string `json:"backend,omitempty"`
	PacketPort         int    `json:"packet_port,omitempty"`
	PreviousUplinkGUID string `json:"previous_uplink_guid,omitempty"`
	Version            int    `json:"version"`
	TapName            string `json:"tap_name"`
	UplinkGUID         string `json:"uplink_guid"`
	Pending            bool   `json:"pending"`
	HostActive         bool   `json:"host_active"`
	PreviousNetwork    bool   `json:"previous_network"`
	PreviousExtra      string `json:"previous_extra"`
}

const networkRecordFile = ".reims-go-network.json"

func readNetworkRecord(dir string) (networkRecord, error) {
	var record networkRecord
	raw, err := os.ReadFile(filepath.Join(dir, networkRecordFile))
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	if json.Unmarshal(raw, &record) != nil || record.Version != 1 {
		return record, networkmsg.Error("record_invalid", nil)
	}
	return record, nil
}
func saveNetworkRecord(dir string, record networkRecord) error {
	return writeNetworkJSON(dir, networkRecordFile, record)
}

func writeNetworkJSON(dir, name string, value any) error {
	if strings.TrimSpace(dir) == "" {
		return networkmsg.Error("directory_missing", nil)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".reims-network-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func (a *App) networkRequest(ctx context.Context, c *reims.Client, detail reims.VMDetail) (networkbridge.Request, int, error) {
	request := networkbridge.Request{Owner: networkbridge.OwnerID(detail.Directory), TapName: detail.BridgeTap}
	vms, err := c.List(ctx)
	if err != nil {
		return request, 0, err
	}
	pid := 0
	for _, vm := range vms {
		if vm.Name == detail.Name && vm.PID != nil {
			pid = *vm.PID
		}
		d := detail
		if vm.Name != detail.Name {
			d, err = c.Show(ctx, vm.Name)
			if err != nil {
				return request, 0, networkmsg.Error("other_vm_unknown", nil)
			}
		}
		if d.NetworkMode == "bridge" {
			request.KnownTaps = append(request.KnownTaps, d.BridgeTap)
			if vm.State == "running" {
				request.BusyTaps = append(request.BusyTaps, d.BridgeTap)
			}
		}
	}
	return request, pid, nil
}

func (a *App) GetVMNetworkSettings(name string) (result VMNetworkSettings, err error) {
	defer a.localizeNetworkError(&err)
	c, err := a.client()
	if err != nil {
		return VMNetworkSettings{}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 30*time.Second)
	defer cancel()
	d, err := c.Show(ctx, name)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	_, pid, err := a.networkRequest(ctx, c, d)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	report, err := networkbridge.Inspect(ctx, d.BridgeTap, pid)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	record, err := readNetworkRecord(d.Directory)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	report.RecoveryPending = report.RecoveryPending || record.Pending
	if reims.PacketBridgePort(d.ExtraArgs) > 0 {
		report.UplinkGUID = record.UplinkGUID
		report.BridgeGUID = ""
		report.BridgeName = ""
		report.Managed = true
		report.Problem = ""
		report.RecoveryPending = record.Pending
		selected := networkbridge.Adapter{}
		for _, adapter := range report.Adapters {
			if strings.EqualFold(adapter.GUID, record.UplinkGUID) {
				selected = adapter
			}
		}
		report.BridgeName = selected.Name
		if record.Backend != "packet" || record.PacketPort != reims.PacketBridgePort(d.ExtraArgs) {
			report.Problem = "packet_configuration_missing"
		} else if selected.GUID == "" || selected.Status != "Up" {
			report.Problem = "uplink_unavailable"
		} else if err := packetbridge.Available(); err != nil {
			report.Problem = "packet_backend_missing"
			report.Notes = append(report.Notes, networkmsg.Summary(err, a.locale()))
		}
		report.Ready = report.Problem == "" && !record.Pending
	}
	journal, err := a.readNetworkMigration()
	if err != nil {
		return VMNetworkSettings{}, err
	}
	if journal != nil && journal.Phase != "committed" {
		report.Ready = false
		report.RecoveryPending = true
	}
	if report.UplinkGUID == "" && d.NetworkMode != "bridge" {
		var connected []networkbridge.Adapter
		for _, adapter := range report.Adapters {
			if adapter.Physical && adapter.Status == "Up" {
				connected = append(connected, adapter)
			}
		}
		if len(connected) == 1 {
			report.UplinkGUID = connected[0].GUID
		}
	}
	adapters := make([]NetworkAdapter, 0, len(report.Adapters))
	for _, adapter := range report.Adapters {
		adapters = append(adapters, NetworkAdapter(adapter))
	}
	return VMNetworkSettings{Adapters: adapters, BridgeGUID: report.BridgeGUID, BridgeName: report.BridgeName, UplinkGUID: report.UplinkGUID, TapName: report.TapName, Ready: report.Ready, LiveBackend: report.LiveBackend, Problem: report.Problem, Managed: report.Managed, RecoveryPending: report.RecoveryPending, Notes: networkmsg.Notes(a.locale(), report.Notes), Mode: d.NetworkMode, Running: pid > 0 || d.State == "running" || a.isVMSuspended(d), Backend: record.Backend}, nil
}

func (a *App) ApplyVMNetwork(name, mode, uplink string) (VMNetworkSettings, error) {
	return a.ApplyVMNetworkBackend(name, mode, uplink, "")
}

func (a *App) ApplyVMNetworkBackend(name, mode, uplink, backend string) (result VMNetworkSettings, err error) {
	defer a.localizeNetworkError(&err)
	a.networkMu.Lock()
	defer a.networkMu.Unlock()
	if mode != "bridge" && mode != "nat" && mode != "off" {
		return VMNetworkSettings{}, networkmsg.Error("mode_invalid", nil)
	}
	c, err := a.client()
	if err != nil {
		return VMNetworkSettings{}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 5*time.Minute)
	defer cancel()
	if err := a.recoverNetworkMigration(ctx, c); err != nil {
		return VMNetworkSettings{}, err
	}
	d, release, err := vmstart.LockMutableVM(ctx, c, name)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	defer release()
	if d.Directory == "" {
		return VMNetworkSettings{}, networkmsg.Error("directory_missing", nil)
	}
	if d.NetworkMode == "custom" {
		return VMNetworkSettings{}, networkmsg.Error("custom_topology", nil)
	}
	request, _, err := a.networkRequest(ctx, c, d)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	record, err := readNetworkRecord(d.Directory)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	global, err := networkbridge.Inspect(ctx, "", 0)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	states, err := a.networkStates(ctx, c, global)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	plan, err := planVMNetwork(states, global, name, mode, uplink, backend)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	if plan.MigrationRequired {
		return a.migrateBridgeNetworks(ctx, c, states, global, name, mode, uplink, plan.Backend, d.Directory)
	}
	for _, vm := range states {
		if vm.Detail.Name == name && vm.Running {
			return VMNetworkSettings{}, networkmsg.Error("stop_first", nil)
		}
	}
	tap := d.BridgeTap
	var independent bool
	var selected networkbridge.Adapter
	if mode == "bridge" {
		report, readErr := networkbridge.Inspect(ctx, "", 0)
		if readErr != nil {
			return VMNetworkSettings{}, readErr
		}
		selected, independent, err = selectPacketUplink(report, uplink, plan.Backend == "packet" || record.Backend == "packet")
		if err != nil {
			return VMNetworkSettings{}, err
		}
	}
	if independent || record.Backend == "packet" || reims.PacketBridgePort(d.ExtraArgs) > 0 {
		return a.applyIndependentNetwork(ctx, c, d, mode, selected, independent, record)
	}
	if tap == "" {
		tap = record.TapName
	}
	if tap == "" {
		tap = networkbridge.TapName(d.Directory)
	}
	request.TapName = tap
	request.UplinkGUID = uplink
	request.KnownTaps = append(request.KnownTaps, tap)
	if d.NetworkMode != "bridge" && record.HostActive {
		// 旧版本可能先保存了 NAT。先完成原事务的宿主恢复，不覆盖其恢复记录。
		recovery := request
		recovery.Action = "release"
		recovery.KeepTap = true
		if _, err := networkbridge.Apply(ctx, recovery); err != nil {
			return VMNetworkSettings{}, networkmsg.Error("previous_restore", err)
		}
		record.Pending = false
		record.HostActive = false
		if err := saveNetworkRecord(d.Directory, record); err != nil {
			return VMNetworkSettings{}, err
		}
	}
	previous := record
	record = networkRecord{Version: 1, TapName: tap, UplinkGUID: uplink, Pending: true, HostActive: mode == "bridge" || d.NetworkMode == "bridge" || previous.HostActive, PreviousNetwork: d.Network, PreviousExtra: d.ExtraArgs}
	if record.UplinkGUID == "" {
		record.UplinkGUID = previous.UplinkGUID
		request.UplinkGUID = record.UplinkGUID
	}
	journalStarted := false
	mutationStarted := false
	beginChange := func() error {
		if journalStarted {
			return nil
		}
		if err := saveNetworkRecord(d.Directory, record); err != nil {
			return err
		}
		journalStarted = true
		return nil
	}
	defer func() {
		// 参数检查或临时生成命令失败且已恢复配置时，不留下新的未完成标记。
		if journalStarted && !mutationStarted {
			if previous.Version == 0 {
				_ = os.Remove(filepath.Join(d.Directory, networkRecordFile))
			} else {
				_ = saveNetworkRecord(d.Directory, previous)
			}
		}
	}()
	rollbackConfig := func() error {
		return c.Set(ctx, reims.SetOpts{Name: name, Network: &d.Network, ExtraArgs: &d.ExtraArgs}, io.Discard, io.Discard)
	}
	command := ""
	previousUplink := ""
	hostChanged := false
	rollbackHost := func() error {
		if !hostChanged {
			return nil
		}
		restore := request
		if d.NetworkMode == "bridge" {
			if previousUplink == "" {
				return networkmsg.Error("previous_uplink_unknown", nil)
			}
			restore.Action = "ensure"
			restore.UplinkGUID = previousUplink
		} else {
			restore.Action = "release"
			restore.KeepTap = true
		}
		_, restoreErr := networkbridge.Apply(ctx, restore)
		return restoreErr
	}
	if mode == "bridge" {
		if uplink == "" {
			return VMNetworkSettings{}, networkmsg.Error("uplink_select", nil)
		}
		if d.NetworkMode == "off" {
			if _, err := reims.BuildNetworkExtra(d.ExtraArgs, "", "off", ""); err != nil {
				return VMNetworkSettings{}, err
			}
			if err := beginChange(); err != nil {
				return VMNetworkSettings{}, err
			}
			// 上游只为启用的内置网络生成设备；停机时暂时生成并立即恢复，避免猜测 MAC/PCI 布局。
			on := true
			if err := c.Set(ctx, reims.SetOpts{Name: name, Network: &on}, io.Discard, io.Discard); err != nil {
				if restoreErr := rollbackConfig(); restoreErr != nil {
					mutationStarted = true
					return VMNetworkSettings{}, networkmsg.Error("generate_restore_failed", nil)
				}
				return VMNetworkSettings{}, err
			}
			command, err = c.CommandText(ctx, name)
			if restoreErr := rollbackConfig(); restoreErr != nil {
				mutationStarted = true
				return VMNetworkSettings{}, networkmsg.Error("generate_restore_pending", nil)
			}
			if err != nil {
				return VMNetworkSettings{}, err
			}
		} else {
			command, err = c.CommandText(ctx, name)
			if err != nil {
				return VMNetworkSettings{}, err
			}
		}
	}
	extra, err := reims.BuildNetworkExtra(d.ExtraArgs, command, mode, tap)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	var preparedReport networkbridge.Report
	if d.NetworkMode == "bridge" {
		oldReport, err := networkbridge.Inspect(ctx, tap, 0)
		if err != nil {
			return VMNetworkSettings{}, err
		}
		previousUplink = oldReport.UplinkGUID
		if previousUplink == "" {
			previousUplink = previous.UplinkGUID
		}
	}
	if mode == "bridge" {
		report, err := networkbridge.Inspect(ctx, tap, 0)
		if err != nil {
			return VMNetworkSettings{}, err
		}
		preparedReport = report
		if bridgeCheckIsNoop(d, mode, uplink, report) {
			if err := reims.VerifyNetworkCommand(command, mode, tap); err != nil {
				return VMNetworkSettings{}, err
			}
			if previous.Pending {
				previous.Pending = false
				previous.HostActive = true
				previous.UplinkGUID = report.UplinkGUID
				if err := saveNetworkRecord(d.Directory, previous); err != nil {
					return VMNetworkSettings{}, err
				}
			}
			return a.GetVMNetworkSettings(name)
		}
		found := false
		for _, adapter := range report.Adapters {
			if adapter.Tap && adapter.Name == tap {
				found = true
			}
		}
		if !found {
			a.mu.Lock()
			cache := filepath.Join(a.cfg.DataRoot, "cache")
			a.mu.Unlock()
			a.emitLog(name, networkmsg.Text(a.locale(), "log.tap_download"))
			request.DriverDir, err = networkbridge.PrepareDriver(ctx, cache)
			if err != nil {
				return VMNetworkSettings{}, err
			}
		}
	}
	if err := beginChange(); err != nil {
		return VMNetworkSettings{}, err
	}
	mutationStarted = true
	network := mode == "nat"
	restored, err := runNetworkTransaction(networkTransaction{
		prepareHost: func() error {
			if mode == "bridge" {
				request.Action = "ensure"
			} else if d.NetworkMode == "bridge" {
				request.Action = "release"
				request.KeepTap = true
			} else {
				return nil
			}
			hostChanged = true
			var err error
			preparedReport, err = networkbridge.Apply(ctx, request)
			return err
		},
		commitConfig: func() error {
			if err := c.Set(ctx, reims.SetOpts{Name: name, Network: &network, ExtraArgs: &extra}, io.Discard, io.Discard); err != nil {
				return networkmsg.Error("config_save", err)
			}
			generated, err := c.CommandText(ctx, name)
			if err != nil {
				return err
			}
			if err := reims.VerifyNetworkCommand(generated, mode, tap); err != nil {
				return err
			}
			record.Pending = false
			record.HostActive = mode == "bridge"
			return saveNetworkRecord(d.Directory, record)
		},
		rollbackConfig: rollbackConfig,
		rollbackHost:   rollbackHost,
	})
	if err != nil {
		if restored {
			record.Pending = false
			record.HostActive = d.NetworkMode == "bridge"
			record.UplinkGUID = previousUplink
			if saveErr := saveNetworkRecord(d.Directory, record); saveErr != nil {
				return VMNetworkSettings{}, errors.Join(err, saveErr)
			}
		}
		return VMNetworkSettings{}, err
	}
	a.emitLog(name, networkmsg.Text(a.locale(), "log.mode_applied", "mode", networkmsg.Text(a.locale(), "mode."+mode)))
	if mode != "bridge" {
		a.mu.Lock()
		srv := a.guestTools
		a.mu.Unlock()
		if srv != nil {
			srv.StopManagementNetwork(name)
		}
	}
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	settings, refreshErr := a.GetVMNetworkSettings(name)
	if refreshErr != nil {
		a.emitLog(name, networkmsg.Text(a.locale(), "log.refresh_failed"))
		return VMNetworkSettings{Mode: mode, TapName: tap, Ready: mode != "bridge" || preparedReport.Ready}, nil
	}
	return settings, nil
}

func bridgeCheckIsNoop(detail reims.VMDetail, mode, uplink string, report networkbridge.Report) bool {
	return mode == "bridge" && detail.NetworkMode == "bridge" && report.Ready && !report.RecoveryPending &&
		strings.EqualFold(strings.Trim(uplink, "{}"), strings.Trim(report.UplinkGUID, "{}"))
}

// prepareVMNetwork 启动前检查实际配置与宿主成员关系；正常桥接不重复提权。
func (a *App) prepareVMNetwork(c *reims.Client, d reims.VMDetail) (err error) {
	defer a.localizeNetworkError(&err)
	ctx, cancel := context.WithTimeout(a.baseCtx(), 5*time.Minute)
	defer cancel()
	if err := a.recoverNetworkMigration(ctx, c, d.Directory); err != nil {
		return err
	}
	record, err := readNetworkRecord(d.Directory)
	if err != nil {
		return err
	}
	if d.NetworkMode != "bridge" && !record.Pending && record.Backend != "packet" {
		return nil
	}
	global, err := networkbridge.Inspect(ctx, "", 0)
	if err != nil {
		return err
	}
	states, err := a.networkStates(ctx, c, global)
	if err != nil {
		return err
	}
	var uplink string
	for _, vm := range states {
		if vm.Detail.Name == d.Name {
			uplink = vm.UplinkGUID
		}
	}
	plan, err := planVMNetwork(states, global, d.Name, d.NetworkMode, uplink)
	if err != nil {
		return err
	}
	if plan.MigrationRequired {
		if _, err := a.migrateBridgeNetworks(ctx, c, states, global, d.Name, d.NetworkMode, uplink, "packet", d.Directory); err != nil {
			return err
		}
		d, err = c.Show(ctx, d.Name)
		if err != nil {
			return err
		}
	}
	record, err = readNetworkRecord(d.Directory)
	if err != nil {
		return err
	}
	if reims.PacketBridgePort(d.ExtraArgs) > 0 {
		return a.preparePacketNetwork(a.baseCtx(), c, d, record)
	}
	if d.NetworkMode != "bridge" && record.Backend == "packet" {
		a.stopPacketBridge(d.Name)
		record.Pending = false
		record.HostActive = false
		record.Backend = ""
		record.PacketPort = 0
		return saveNetworkRecord(d.Directory, record)
	}
	if d.NetworkMode != "bridge" && !record.Pending {
		return nil
	}
	request, _, err := a.networkRequest(ctx, c, d)
	if err != nil {
		return err
	}
	request.TapName = d.BridgeTap
	if d.NetworkMode != "bridge" {
		if !record.HostActive {
			record.Pending = false
			return saveNetworkRecord(d.Directory, record)
		}
		request.Action = "release"
		request.TapName = record.TapName
		request.KnownTaps = append(request.KnownTaps, record.TapName)
		if _, err := networkbridge.Apply(ctx, request); err != nil {
			return err
		}
		record.Pending = false
		record.HostActive = false
		return saveNetworkRecord(d.Directory, record)
	}
	report, err := networkbridge.Inspect(ctx, d.BridgeTap, 0)
	if err != nil {
		return err
	}
	if report.Ready && !record.Pending {
		return nil
	}
	request.Action = "ensure"
	request.UplinkGUID = record.UplinkGUID
	if request.UplinkGUID == "" {
		request.UplinkGUID = report.UplinkGUID
	}
	found := false
	for _, adapter := range report.Adapters {
		if adapter.Tap && adapter.Name == d.BridgeTap {
			found = true
		}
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
	if request.UplinkGUID == "" {
		return networkmsg.Error("bridge_uplink_unavailable", nil)
	}
	if _, err := networkbridge.Apply(ctx, request); err != nil {
		return err
	}
	record.Version = 1
	record.TapName = d.BridgeTap
	record.UplinkGUID = request.UplinkGUID
	record.Pending = false
	record.HostActive = true
	return saveNetworkRecord(d.Directory, record)
}
