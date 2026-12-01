package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/networkmsg"
)

const networkMigrationFile = ".reims-go-network-migration.json"

type migrationHostOps struct {
	inspect func(context.Context) (networkbridge.Report, error)
	apply   func(context.Context, networkbridge.Request) (networkbridge.Report, error)
	driver  func(context.Context, string) (string, error)
	open    func(string, networkbridge.Adapter, string, int) error
	close   func(string)
}

func (a *App) migrationOps() *migrationHostOps {
	return &migrationHostOps{
		inspect: func(ctx context.Context) (networkbridge.Report, error) { return networkbridge.Inspect(ctx, "", 0) },
		apply:   networkbridge.Apply, driver: networkbridge.PrepareDriver,
		open: func(name string, adapter networkbridge.Adapter, mac string, port int) error {
			_, err := a.ensurePacketBridge(name, adapter, mac, port)
			return err
		},
		close: a.stopPacketBridge,
	}
}

type networkMigrationVM struct {
	Name, Directory, Mode, Extra, Uplink, NativeTap string
	Network                                         bool
	Record                                          networkRecord
	CleanupTaps                                     []string
	Change, DesiredReady, DesiredNetwork            bool
	DesiredMode, DesiredUplink, DesiredExtra        string
	DesiredRecord                                   networkRecord
	DesiredTap                                      string
	DesiredTapExisted                               bool
}

type networkMigration struct {
	Version     int
	Phase       string
	Backend     string
	HostStarted bool
	DriverDir   string
	VMs         []networkMigrationVM
}

func (a *App) networkMigrationRoot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.DataRoot
}

func (a *App) readNetworkMigration() (*networkMigration, error) {
	raw, err := os.ReadFile(filepath.Join(a.networkMigrationRoot(), networkMigrationFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var journal networkMigration
	if len(raw) > 16<<20 || json.Unmarshal(raw, &journal) != nil || journal.Version != 1 || len(journal.VMs) == 0 ||
		(journal.Backend != "" && journal.Backend != "native" && journal.Backend != "packet") ||
		!slices.Contains([]string{"preparing", "prepared", "applying", "recovering", "committed"}, journal.Phase) {
		return nil, networkmsg.Error("migration_record_invalid", nil)
	}
	names := map[string]bool{}
	for _, vm := range journal.VMs {
		if vm.Name == "" || vm.Directory == "" || names[vm.Name] {
			return nil, networkmsg.Error("migration_identity_invalid", nil)
		}
		names[vm.Name] = true
	}
	return &journal, nil
}

func (a *App) saveNetworkMigration(journal *networkMigration) error {
	return writeNetworkJSON(a.networkMigrationRoot(), networkMigrationFile, journal)
}

func (a *App) removeNetworkMigration() error {
	err := os.Remove(filepath.Join(a.networkMigrationRoot(), networkMigrationFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// 未完成整组恢复时保留快照所引用的配置和虚拟机身份。
func (a *App) requireNetworkMigrationComplete() (err error) {
	defer a.localizeNetworkError(&err)
	journal, err := a.readNetworkMigration()
	if err != nil {
		return err
	}
	if journal != nil && journal.Phase != "committed" {
		return networkmsg.Error("migration_pending", nil)
	}
	return nil
}

func migrationKnownTaps(journal *networkMigration) []string {
	var names []string
	for _, vm := range journal.VMs {
		for _, name := range append(slices.Clone(vm.CleanupTaps), vm.NativeTap, vm.DesiredTap) {
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func migrationRequest(journal *networkMigration, vm networkMigrationVM, tap string) networkbridge.Request {
	return networkbridge.Request{Owner: networkbridge.OwnerID(vm.Directory), TapName: tap, UplinkGUID: vm.Uplink,
		KnownTaps: migrationKnownTaps(journal), DriverDir: journal.DriverDir}
}

// 仅删除与已知虚拟机身份对应的旧 TAP；未知桥成员会阻止整个迁移。
func validateMigrationAdapters(journal *networkMigration, adapters []networkbridge.Adapter) error {
	known := migrationKnownTaps(journal)
	for _, vm := range journal.VMs {
		if vm.DesiredMode != "bridge" {
			continue
		}
		selected := networkAdapter(adapters, vm.DesiredUplink)
		if !selected.Physical || selected.Status != "Up" {
			return networkmsg.Error("vm_uplink_down", nil, "name", vm.Name)
		}
		if !selected.Bridged {
			continue
		}
		hasOwnedTap := false
		for _, member := range adapters {
			if !member.Bridged || adapterGUIDKey(member.BridgeGUID) != adapterGUIDKey(selected.BridgeGUID) || member.Physical || member.Bridge {
				continue
			}
			if !member.Tap || !strings.HasPrefix(member.Name, "Reims-") || !slices.Contains(known, member.Name) {
				return networkmsg.Error("uplink_foreign_members", nil, "name", selected.Name)
			}
			hasOwnedTap = true
		}
		if !hasOwnedTap {
			return networkmsg.Error("uplink_foreign_bridge", nil, "name", selected.Name)
		}
	}
	return nil
}

func migrationOriginalMatches(vm networkMigrationVM, current reims.VMDetail) bool {
	if !strings.EqualFold(filepath.Clean(vm.Directory), filepath.Clean(current.Directory)) {
		return false
	}
	if sameNetworkExtra(current.ExtraArgs, vm.Extra) && (current.Network == vm.Network || (vm.Mode == "off" && current.Network)) {
		return true
	}
	return vm.DesiredReady && sameNetworkExtra(current.ExtraArgs, vm.DesiredExtra) && current.Network == vm.DesiredNetwork
}

// 上游保存时会规范化引号；比较参数值，仍然拒绝任何实际参数变更。
func sameNetworkExtra(left, right string) bool {
	if left == right {
		return true
	}
	leftArgs, leftErr := reims.ShellArgs(left)
	rightArgs, rightErr := reims.ShellArgs(right)
	return leftErr == nil && rightErr == nil && slices.Equal(leftArgs, rightArgs)
}

func (a *App) migrationStatesStopped(ctx context.Context, c networkControlClient, journal *networkMigration) error {
	states, err := a.networkStates(ctx, c, networkbridge.Report{})
	if err != nil {
		return err
	}
	if err := requireNetworkMigrationStopped(states); err != nil {
		return err
	}
	for _, saved := range journal.VMs {
		found := false
		for _, current := range states {
			if saved.Name == current.Detail.Name {
				found = migrationOriginalMatches(saved, current.Detail)
			}
		}
		if !found {
			return networkmsg.Error("vm_changed", nil, "name", saved.Name)
		}
	}
	return nil
}

func (a *App) restoreMigrationConfigs(ctx context.Context, c networkControlClient, journal *networkMigration) error {
	if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
		return err
	}
	var failures []error
	for _, vm := range journal.VMs {
		current, err := c.Show(ctx, vm.Name)
		if err == nil && (current.Network != vm.Network || !sameNetworkExtra(current.ExtraArgs, vm.Extra)) {
			err = c.Set(ctx, reims.SetOpts{Name: vm.Name, Network: &vm.Network, ExtraArgs: &vm.Extra}, io.Discard, io.Discard)
		}
		if err != nil {
			failures = append(failures, networkmsg.Error("restore_vm_config", err, "name", vm.Name))
		}
	}
	return errors.Join(failures...)
}

func (a *App) restoreMigrationHost(ctx context.Context, c networkControlClient, journal *networkMigration) error {
	if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
		return err
	}
	ops := a.migrationOps()
	for _, vm := range journal.VMs {
		if vm.Change {
			ops.close(vm.Name)
		}
	}
	var failures []error
	// 反向迁移失败时先释放新加入的原生端口，恢复出口后才能重新打开旧 Npcap 通道。
	if journal.Backend == "native" && journal.HostStarted {
		for _, vm := range journal.VMs {
			if vm.DesiredTap == "" || vm.DesiredTap == vm.NativeTap {
				continue
			}
			req := migrationRequest(journal, vm, vm.DesiredTap)
			req.Action, req.UplinkGUID = "release", vm.DesiredUplink
			req.KeepTap, req.RemoveTap = vm.DesiredTapExisted, !vm.DesiredTapExisted
			if _, err := ops.apply(ctx, req); err != nil {
				failures = append(failures, networkmsg.Error("release_vm_port", err, "name", vm.Name))
			}
		}
		if err := errors.Join(failures...); err != nil {
			return err
		}
	}
	for _, vm := range journal.VMs {
		if vm.NativeTap == "" {
			continue
		}
		req := migrationRequest(journal, vm, vm.NativeTap)
		req.Action = "ensure"
		if _, err := ops.apply(ctx, req); err != nil {
			failures = append(failures, networkmsg.Error("restore_vm_bridge", err, "name", vm.Name))
		}
	}
	for _, vm := range journal.VMs {
		if !vm.Change || reims.PacketBridgePort(vm.Extra) == 0 {
			continue
		}
		global, err := ops.inspect(ctx)
		if err == nil {
			var command, mac string
			command, err = c.CommandText(ctx, vm.Name)
			if err == nil {
				mac, err = reims.MainNetworkMAC(command)
			}
			if err == nil {
				err = ops.open(vm.Name, networkAdapter(global.Adapters, vm.Uplink), mac, reims.PacketBridgePort(vm.Extra))
			}
		}
		if err != nil {
			failures = append(failures, networkmsg.Error("restore_vm_channel", err, "name", vm.Name))
		}
	}
	return errors.Join(failures...)
}

func (a *App) restoreMigrationRecords(journal *networkMigration) error {
	var failures []error
	for _, vm := range journal.VMs {
		if !vm.Change {
			continue
		}
		var err error
		if vm.Record.Version == 0 {
			err = os.Remove(filepath.Join(vm.Directory, networkRecordFile))
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else {
			err = saveNetworkRecord(vm.Directory, vm.Record)
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// 全局日志存在期间不允许启动任一虚拟机；恢复也必须先确认全部已关机。
func (a *App) recoverNetworkMigration(ctx context.Context, c networkControlClient, heldDirs ...string) error {
	journal, err := a.readNetworkMigration()
	if err != nil || journal == nil {
		return err
	}
	if journal.Phase == "committed" {
		_ = a.removeNetworkMigration()
		return nil
	}
	release, _, err := lockNetworkVMs(ctx, c, heldDirs...)
	if err != nil {
		return err
	}
	defer release()
	if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
		return err
	}
	journal.Phase = "recovering"
	if err := a.saveNetworkMigration(journal); err != nil {
		return err
	}
	configErr := a.restoreMigrationConfigs(ctx, c, journal)
	hostErr := a.restoreMigrationHost(ctx, c, journal)
	if err := errors.Join(configErr, hostErr); err != nil {
		return networkmsg.Error("migration_restore", err)
	}
	if err := a.restoreMigrationRecords(journal); err != nil {
		return err
	}
	return a.removeNetworkMigration()
}

func (a *App) buildNetworkMigration(states []networkVMState, adapters []networkbridge.Adapter, name, mode, uplink string, selection ...string) (*networkMigration, error) {
	backend := "packet"
	if len(selection) > 0 {
		backend = selection[0]
	}
	if _, err := planVMNetwork(states, networkbridge.Report{Adapters: adapters}, name, mode, uplink, backend); err != nil {
		return nil, err
	}
	journal := &networkMigration{Version: 1, Phase: "preparing", Backend: backend}
	usedTaps := map[string]string{}
	for _, state := range states {
		d := state.Detail
		vm := networkMigrationVM{Name: d.Name, Directory: d.Directory, Mode: d.NetworkMode, Extra: d.ExtraArgs, Network: d.Network,
			Record: state.Record, Uplink: state.UplinkGUID, NativeTap: nativeNetworkTap(state), DesiredMode: d.NetworkMode, DesiredUplink: state.UplinkGUID}
		if d.Name == name {
			vm.DesiredMode, vm.DesiredUplink = mode, uplink
		}
		vm.Change = d.NetworkMode == "bridge" || d.Name == name
		if backend == "native" {
			if !vm.Change {
				continue
			}
			if vm.DesiredMode == "bridge" {
				vm.DesiredTap = vm.NativeTap
				if vm.DesiredTap == "" {
					vm.DesiredTap = state.Record.TapName
				}
				if vm.DesiredTap == "" {
					vm.DesiredTap = networkbridge.TapName(d.Directory)
				}
				if !strings.HasPrefix(vm.DesiredTap, "Reims-") {
					return nil, networkmsg.Error("tap_unmanaged", nil, "name", d.Name)
				}
				if owner := usedTaps[vm.DesiredTap]; owner != "" && owner != d.Name {
					return nil, networkmsg.Error("tap_shared_target", nil)
				}
				usedTaps[vm.DesiredTap] = d.Name
				selected := networkAdapter(adapters, vm.DesiredUplink)
				for _, adapter := range adapters {
					if adapter.Name != vm.DesiredTap {
						continue
					}
					if !adapter.Tap || (adapter.Bridged && adapterGUIDKey(adapter.BridgeGUID) != adapterGUIDKey(selected.BridgeGUID)) {
						return nil, networkmsg.Error("tap_target_busy", nil, "name", d.Name)
					}
					vm.DesiredTapExisted = true
				}
			}
			journal.VMs = append(journal.VMs, vm)
			continue
		}
		for _, tap := range []string{d.BridgeTap, state.Record.TapName, networkbridge.TapName(d.Directory)} {
			for _, adapter := range adapters {
				if !adapter.Tap || adapter.Name != tap || slices.Contains(vm.CleanupTaps, tap) {
					continue
				}
				if !strings.HasPrefix(tap, "Reims-") {
					return nil, networkmsg.Error("tap_external", nil, "name", d.Name)
				}
				if owner := usedTaps[tap]; owner != "" && owner != d.Name {
					return nil, networkmsg.Error("tap_shared", nil, "name", tap)
				}
				usedTaps[tap] = d.Name
				vm.CleanupTaps = append(vm.CleanupTaps, tap)
			}
		}
		if vm.Change || len(vm.CleanupTaps) > 0 {
			journal.VMs = append(journal.VMs, vm)
		}
	}
	return journal, validateMigrationAdapters(journal, adapters)
}

func (a *App) prepareMigrationConfig(ctx context.Context, c networkControlClient, vm *networkMigrationVM) error {
	if !vm.Change {
		return nil
	}
	command, err := c.CommandText(ctx, vm.Name)
	if err == nil && vm.DesiredMode == "bridge" && vm.Mode == "off" {
		on := true
		err = c.Set(ctx, reims.SetOpts{Name: vm.Name, Network: &on}, io.Discard, io.Discard)
		if err == nil {
			command, err = c.CommandText(ctx, vm.Name)
		}
		err = errors.Join(err, c.Set(ctx, reims.SetOpts{Name: vm.Name, Network: &vm.Network, ExtraArgs: &vm.Extra}, io.Discard, io.Discard))
	}
	if err != nil {
		return err
	}
	vm.DesiredNetwork = vm.DesiredMode == "nat"
	vm.DesiredRecord = networkRecord{Version: 1, TapName: networkbridge.TapName(vm.Directory), UplinkGUID: vm.DesiredUplink,
		Pending: true, HostActive: vm.DesiredMode == "bridge", PreviousNetwork: vm.Network, PreviousExtra: vm.Extra, PreviousUplinkGUID: vm.Uplink}
	if vm.DesiredMode == "bridge" && vm.DesiredTap == "" {
		vm.DesiredRecord.Backend = "packet"
		port := reims.PacketBridgePort(vm.Extra)
		if port == 0 {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				return err
			}
			port = listener.Addr().(*net.TCPAddr).Port
			listener.Close()
		}
		vm.DesiredRecord.PacketPort = port
		vm.DesiredExtra, err = reims.BuildPacketBridgeExtra(vm.Extra, command, port)
	} else {
		tap := vm.NativeTap
		if vm.DesiredTap != "" {
			tap = vm.DesiredTap
			vm.DesiredRecord.Backend, vm.DesiredRecord.TapName = "native", tap
		}
		vm.DesiredExtra, err = reims.BuildNetworkExtra(vm.Extra, command, vm.DesiredMode, tap)
	}
	vm.DesiredReady = err == nil
	return err
}

func (a *App) migrateBridgeNetworks(ctx context.Context, c networkControlClient, states []networkVMState, report networkbridge.Report, name, mode, uplink, backend string, heldDirs ...string) (VMNetworkSettings, error) {
	if err := requireNetworkMigrationStopped(states); err != nil {
		return VMNetworkSettings{}, err
	}
	release, lockedDirs, err := lockNetworkVMs(ctx, c, heldDirs...)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	defer release()
	states, err = a.networkStates(ctx, c, report)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	if err := requireNetworkMigrationStopped(states); err != nil {
		return VMNetworkSettings{}, err
	}
	ops := a.migrationOps()
	journal, err := a.buildNetworkMigration(states, report.Adapters, name, mode, uplink, backend)
	if err != nil {
		return VMNetworkSettings{}, err
	}
	if backend == "packet" || slices.ContainsFunc(states, usesPacketNetwork) {
		if err := a.ensureNpcap(ctx, c, lockedDirs...); err != nil {
			return VMNetworkSettings{}, err
		}
	}
	// 删除旧 TAP 前备好经过签名校验的驱动，失败时才能按原名称重建。
	for _, vm := range journal.VMs {
		if vm.NativeTap != "" || vm.DesiredTap != "" {
			journal.DriverDir, err = ops.driver(ctx, filepath.Join(a.networkMigrationRoot(), "cache"))
			if err != nil {
				return VMNetworkSettings{}, err
			}
			break
		}
	}
	if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
		return VMNetworkSettings{}, err
	}
	if err := a.saveNetworkMigration(journal); err != nil {
		return VMNetworkSettings{}, err
	}
	fail := func(cause error) (VMNetworkSettings, error) {
		recoveryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if recoveryErr := a.recoverNetworkMigration(recoveryCtx, c, lockedDirs...); recoveryErr != nil {
			return VMNetworkSettings{}, errors.Join(cause, recoveryErr)
		}
		return VMNetworkSettings{}, networkmsg.Error("migration_rolled_back", cause)
	}
	for i := range journal.VMs {
		if err := a.prepareMigrationConfig(ctx, c, &journal.VMs[i]); err != nil {
			return fail(err)
		}
		if err := a.saveNetworkMigration(journal); err != nil {
			return fail(err)
		}
	}
	journal.Phase = "prepared"
	if err := a.saveNetworkMigration(journal); err != nil {
		return fail(err)
	}
	for _, vm := range journal.VMs {
		if vm.Change {
			if err := saveNetworkRecord(vm.Directory, vm.DesiredRecord); err != nil {
				return fail(err)
			}
		}
	}
	journal.HostStarted = true
	if err := a.saveNetworkMigration(journal); err != nil {
		return fail(err)
	}
	if backend == "native" {
		for _, vm := range journal.VMs {
			if vm.Change {
				ops.close(vm.Name)
			}
		}
		for _, vm := range journal.VMs {
			if vm.DesiredTap == "" {
				continue
			}
			if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
				return fail(err)
			}
			req := migrationRequest(journal, vm, vm.DesiredTap)
			req.Action, req.UplinkGUID = "ensure", vm.DesiredUplink
			if _, err := ops.apply(ctx, req); err != nil {
				return fail(err)
			}
		}
	} else {
		for _, vm := range journal.VMs {
			for _, tap := range vm.CleanupTaps {
				if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
					return fail(err)
				}
				req := migrationRequest(journal, vm, tap)
				req.Action, req.RemoveTap = "release", true
				if _, err := ops.apply(ctx, req); err != nil {
					return fail(err)
				}
			}
		}
		global, err := ops.inspect(ctx)
		if err != nil {
			return fail(err)
		}
		for _, vm := range journal.VMs {
			if !vm.Change || vm.DesiredMode != "bridge" {
				continue
			}
			adapter := networkAdapter(global.Adapters, vm.DesiredUplink)
			if !adapter.Physical || adapter.Status != "Up" || adapter.Bridged {
				return fail(networkmsg.Error("uplink_not_released", nil, "name", adapter.Name))
			}
			mac, err := reims.MainNetworkMAC(vm.DesiredExtra)
			if err != nil {
				return fail(err)
			}
			if err := ops.open(vm.Name, adapter, mac, vm.DesiredRecord.PacketPort); err != nil {
				return fail(err)
			}
		}
	}
	journal.Phase = "applying"
	if err := a.saveNetworkMigration(journal); err != nil {
		return fail(err)
	}
	for _, vm := range journal.VMs {
		if !vm.Change {
			continue
		}
		if err := a.migrationStatesStopped(ctx, c, journal); err != nil {
			return fail(err)
		}
		if err := c.Set(ctx, reims.SetOpts{Name: vm.Name, Network: &vm.DesiredNetwork, ExtraArgs: &vm.DesiredExtra}, io.Discard, io.Discard); err != nil {
			return fail(err)
		}
		command, err := c.CommandText(ctx, vm.Name)
		if err == nil {
			err = reims.VerifyNetworkCommand(command, vm.DesiredMode, vm.DesiredTap)
		}
		if err != nil {
			return fail(err)
		}
	}
	for _, vm := range journal.VMs {
		if vm.Change {
			record := vm.DesiredRecord
			record.Pending = false
			if err := saveNetworkRecord(vm.Directory, record); err != nil {
				return fail(err)
			}
		}
	}
	journal.Phase = "committed"
	if err := a.saveNetworkMigration(journal); err != nil {
		return fail(err)
	}
	_ = a.removeNetworkMigration()
	a.emitLog(name, networkmsg.Text(a.locale(), "log.migrated", "backend", networkmsg.Text(a.locale(), "backend."+backend)))
	settings, refreshErr := a.GetVMNetworkSettings(name)
	if refreshErr != nil {
		a.emitLog(name, networkmsg.Text(a.locale(), "log.refresh_failed"))
		return VMNetworkSettings{Mode: mode, Backend: backend, UplinkGUID: uplink, Ready: true}, nil
	}
	return settings, nil
}
