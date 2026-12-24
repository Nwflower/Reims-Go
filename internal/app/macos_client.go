package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// requireMacOSEnabled refuses native macOS flows while the user has disabled
// macOS VM Support: its VMs then show as driver_unavailable, and the native
// pages must not act on them behind the plugin's back. It reads the persisted
// choice rather than the live driver so startup work racing plugin activation
// is not refused.
func (a *App) requireMacOSEnabled() error {
	a.mu.Lock()
	if a.shell.migratingData {
		err := a.requireWritableDataRootLocked()
		a.mu.Unlock()
		return err
	}
	mgr, loc := a.pluginMgr, a.cfg.Locale
	a.mu.Unlock()
	if mgr == nil || mgr.DesiredFor(guest.ID, true) {
		return nil
	}
	return errors.New(i18n.T(i18n.EffectiveLocale(loc), "err.macos.disabled"))
}

func (a *App) client() (*reims.Client, error) {
	if err := a.requireMacOSEnabled(); err != nil {
		return nil, err
	}
	cfg := a.runtimeConfig()
	active, err := rt.ResolveActive(&cfg)
	if err != nil {
		return nil, fmt.Errorf("%s", i18n.T(cfg.Locale, "err.runtime_not_installed"))
	}
	return reims.NewClient(&cfg, *active), nil
}

func (a *App) relocateRegisteredVMs(dataRoot, previousDataRoot string) {
	updated, err := reims.RelocateRegisteredVMs(dataRoot, previousDataRoot)
	if err != nil {
		a.emitLog("app", "Relocate VM registry paths failed: "+err.Error())
		return
	}
	if updated > 0 {
		a.emitLog("app", fmt.Sprintf("Updated %d VM registry path(s) for data folder %s", updated, dataRoot))
	}
}

type vmNetworkLock struct {
	mu   sync.Mutex
	refs int
}

func (a *App) lockVMNetwork(name string) func() {
	key := strings.ToLower(strings.TrimSpace(name))
	a.net.vmNetworkLocksMu.Lock()
	entry, _ := a.net.vmNetworkLocks.LoadOrStore(key, &vmNetworkLock{})
	lock := entry.(*vmNetworkLock)
	// 等待者先取得引用，避免当前持有者退出时把同一 VM 拆成两把锁。
	lock.refs++
	a.net.vmNetworkLocksMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		a.net.vmNetworkLocksMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			a.net.vmNetworkLocks.Delete(key)
		}
		a.net.vmNetworkLocksMu.Unlock()
	}
}

func (a *App) tempDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg == nil {
		return ""
	}
	return a.cfg.TempDir()
}

func (a *App) activeQemuPath() string {
	cfg := a.runtimeConfig()
	if cfg.DataRoot == "" {
		return ""
	}
	active, err := rt.ResolveActive(&cfg)
	if err != nil || active == nil {
		return ""
	}
	return active.QemuPath()
}

func (a *App) npcapPluginEnabled() bool {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return true
	}
	if mgr.Registry().IsActive(builtin.IDNpcapBridge) {
		return true
	}
	return mgr.DesiredFor(builtin.IDNpcapBridge, true) && mgr.Registry().StateOf(builtin.IDNpcapBridge) != plugin.StateFailed
}

// prepareManagedVMNetwork 由所属驱动在持有虚拟机操作锁时调用。
// 仅对桥接 VM 获取共享启动锁并准备 Npcap/管理通道；NAT 与无网络 VM 零锁直通。
func (a *App) prepareManagedVMNetwork(ctx context.Context, name string, resume bool) (release func(), err error) {
	defer a.localizeNetworkError(&err)
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	d, err := c.Show(ctx, name)
	if err != nil {
		return nil, err
	}
	record, err := reims.ReadNetworkRecord(d.Directory)
	if err != nil {
		return nil, err
	}
	if record.Corrupt {
		return nil, networkmsg.Error("record_invalid", nil)
	}
	if record.Pending {
		return nil, networkmsg.Error("packet_pending", nil)
	}
	if err := record.CheckManagedBridge(d.ExtraArgs); err != nil {
		return nil, err
	}
	if record.Mode == "provider" {
		// The guest must never run on a path other than the provider.
		if d.NetworkMode != "provider" || reims.HasOtherNetworkPath(d.ExtraArgs) {
			return nil, networkmsg.Error("provider_conflict", nil)
		}
		return nil, a.attachProviderVM(ctx, d, record, resume)
	}
	if d.NetworkMode != "bridge" {
		if !resume {
			a.stopPacketBridge(d.Name)
		}
		return nil, nil
	}
	if !a.npcapPluginEnabled() {
		return nil, networkmsg.Error("plugin_disabled", nil)
	}
	releaseGuard, err := packetbridge.AcquireBridgeStart()
	if err != nil {
		return nil, err
	}
	if resume {
		err = a.restoreVMNetworkChannels(ctx, c, d, record)
	} else {
		err = a.preparePacketNetwork(ctx, c, d, record, false)
	}
	if err != nil {
		releaseGuard()
		return nil, err
	}
	return releaseGuard, nil
}

// attachProviderVM attaches the plugin uplink before QEMU connects to it. A
// resume reuses the sealed channel; a cold start records the file the start
// hook builds the card for. Any failure stops the start.
func (a *App) attachProviderVM(ctx context.Context, d reims.VMDetail, record reims.NetworkRecord, sealed bool) error {
	sock, mac, err := reims.ProviderChannel(d, record, a.tempDir(), sealed)
	if err != nil {
		return err
	}
	if !sealed && !sameSocketPath(record.SocketPath, sock) {
		record.SocketPath = sock
		if err := reims.SaveNetworkRecord(d.Directory, record.Committed()); err != nil {
			return err
		}
	}
	return a.attachProviderNetwork(ctx, d.Name, record.Provider, sock, mac)
}

func providerVMOf(d reims.VMDetail, record reims.NetworkRecord) providerVM {
	sock, mac, err := reims.ProviderChannel(d, record, "", true)
	return providerVM{name: d.Name, dir: d.Directory, provider: record.Provider, sock: sock, mac: mac, netdev: reims.PacketBridgeID, err: err}
}

// runningProviderVMs lists the running VMs whose only network is a plugin uplink.
func (a *App) runningProviderVMs(ctx context.Context) []providerVM {
	c, err := a.client()
	if err != nil {
		return nil
	}
	vms, err := c.List(ctx)
	if err != nil {
		return nil
	}
	var out []providerVM
	for _, vm := range vms {
		if vm.State != "running" {
			continue
		}
		if d, err := c.Show(ctx, vm.Name); err == nil && d.NetworkMode == "provider" {
			if record, err := reims.ReadNetworkRecord(d.Directory); err == nil && !record.Corrupt && !record.Pending {
				out = append(out, providerVMOf(d, record))
			}
		}
	}
	return out
}

// switchProviderVM moves a running provider VM to the plugin uplink ref.
func (a *App) switchProviderVM(ctx context.Context, d reims.VMDetail, ref string, previous reims.NetworkRecord) error {
	vm := providerVMOf(d, previous)
	next := reims.NetworkRecord{Version: 1, Mode: "provider", Provider: ref, SocketPath: vm.sock}
	return a.switchProviderNetwork(ctx, vm, ref, func() error { return reims.SaveNetworkRecord(d.Directory, next) })
}

// ARM-only installations have no reims-ctl. Always check the full driver inventory,
// and additionally lock reims-ctl VMs whenever that runtime is installed.
func (a *App) ensureNpcap(ctx context.Context, c networkControlClient, heldDirs ...string) error {
	if packetbridge.Available() == nil {
		return nil
	}
	if c != nil {
		release, _, err := lockNetworkVMs(ctx, c, heldDirs...)
		if err != nil {
			return err
		}
		defer release()
	}
	checkIdle := func() error {
		running, err := a.networkRunningVMs(ctx)
		if err != nil {
			return err
		}
		if len(running) > 0 {
			return networkmsg.Error("all_stop_first", nil, "names", strings.Join(running, ", "))
		}
		return nil
	}
	if err := checkIdle(); err != nil {
		return err
	}
	a.mu.Lock()
	root := a.cfg.DataRoot
	a.mu.Unlock()
	return packetbridge.EnsureInstalled(ctx, filepath.Join(root, "cache"), checkIdle, func(key string) { a.emitLog("network", networkmsg.Text(a.locale(), key)) })
}

// 恢复挂起虚拟机仅重开已保存的宿主通道，不修改封存的设备参数。
func (a *App) restoreVMNetworkChannels(ctx context.Context, c *reims.Client, d reims.VMDetail, record reims.NetworkRecord) error {
	if err := requireExistingUnixNetwork(d); err != nil {
		return err
	}
	if err := a.preparePacketNetwork(ctx, c, d, record, true); err != nil {
		return err
	}
	cfg, ok := guesttools.ReadVMConfig(d.Directory)
	hasMgmt := (cfg.ManagementOutSock != "" && cfg.ManagementInSock != "") || (cfg.ManagementOutPort > 0 && cfg.ManagementInPort > 0)
	if ok && hasMgmt && a.guestToolsEnabled() {
		srv, _, err := a.ensureGuestToolsBridge()
		if err != nil {
			return err
		}
		cfg.VMDir = d.Directory
		cfg.QEMUPath = a.activeQemuPath()
		if _, err := srv.EnsureManagementNetwork(cfg); err != nil {
			return err
		}
		validated, _ := a.validatedShareConfig(cfg)
		srv.RegisterVM(validated)
	}
	return nil
}

// 旧挂起参数不能原地改写；先拒绝全部旧端点，避免只恢复了一半通道。
func requireExistingUnixNetwork(d reims.VMDetail) error {
	if err := reims.RequireUnixNetworkTransports(d.ExtraArgs); err != nil {
		return err
	}
	if err := packetbridge.RequireUnixEndpoint(reims.PacketBridgeSocket(d.ExtraArgs), reims.PacketBridgePort(d.ExtraArgs)); err != nil {
		return err
	}
	cfg, ok, err := guesttools.ReadVMConfigStrict(d.Directory)
	if err != nil {
		return networkmsg.Error("management_channel", err)
	}
	if ok && (cfg.ManagementOutSock != "" || cfg.ManagementInSock != "" || cfg.ManagementOutPort != 0 || cfg.ManagementInPort != 0) {
		if err := packetbridge.RequireUnixEndpoint(cfg.ManagementOutSock, cfg.ManagementOutPort); err != nil {
			return err
		}
		return packetbridge.RequireUnixEndpoint(cfg.ManagementInSock, cfg.ManagementInPort)
	}
	return nil
}

// InstallNpcap 供网络设置及新建向导使用，与自动准备共享相同的关机检查。
func (a *App) InstallNpcap() (err error) {
	defer a.localizeNetworkError(&err)
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 20*time.Minute)
	defer cancel()
	cfg := a.runtimeConfig()
	if _, err := rt.ResolveActive(&cfg); errors.Is(err, rt.ErrNoActiveRuntime) {
		return a.ensureNpcap(ctx, nil)
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	return a.ensureNpcap(ctx, c)
}

// 整组网络操作与 GUI、CLI 共用虚拟机锁；调用方已持有的锁由调用方释放。
func lockNetworkVMs(ctx context.Context, c networkControlClient, heldDirs ...string) (func(), []string, error) {
	key := func(dir string) string { return strings.ToLower(filepath.Clean(dir)) }
	held := make(map[string]bool, len(heldDirs))
	for _, dir := range heldDirs {
		held[key(dir)] = true
	}
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	list, err := c.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	dirs := make(map[string]string, len(list))
	lockedDirs := append([]string(nil), heldDirs...)
	for _, item := range list {
		d, err := c.Show(ctx, item.Name)
		if err == nil && strings.TrimSpace(d.Directory) == "" {
			err = networkmsg.Error("directory_missing", nil)
		}
		if err == nil && !held[key(d.Directory)] {
			var unlock func()
			unlock, err = reims.LockVMDirectory(d.Directory)
			if err == nil {
				releases = append(releases, unlock)
				held[key(d.Directory)] = true
				lockedDirs = append(lockedDirs, d.Directory)
			}
		}
		if err != nil {
			release()
			return nil, nil, networkmsg.Error("vm_lock", err, "name", item.Name)
		}
		dirs[item.Name] = key(d.Directory)
	}
	// 加锁后重新核对身份，避免外部操作在初次读取与取得锁之间移动虚拟机。
	current, err := c.List(ctx)
	if err == nil && len(current) != len(list) {
		err = networkmsg.Error("vm_list_changed", nil)
	}
	if err == nil {
		for _, item := range current {
			d, readErr := c.Show(ctx, item.Name)
			if readErr != nil {
				err = readErr
				break
			}
			if dirs[item.Name] != key(d.Directory) {
				err = networkmsg.Error("vm_directory_changed", nil, "name", item.Name)
				break
			}
		}
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return release, lockedDirs, nil
}

type networkControlClient interface {
	List(context.Context) ([]reims.VMListItem, error)
	Show(context.Context, string) (reims.VMDetail, error)
	CommandText(context.Context, string) (string, error)
	Set(context.Context, reims.SetOpts, io.Writer, io.Writer) error
}

type VMNetworkPlan struct {
	NpcapInstalled bool     `json:"npcap_installed"`
	RunningVMs     []string `json:"running_vms"`
}

func adapterGUIDKey(guid string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(guid), "{}"))
}

func networkVMRunning(item reims.VMListItem, detail reims.VMDetail, transition string) bool {
	active := func(state string) bool {
		return slices.Contains([]string{"running", "starting", "stopping", "paused", "suspended", "suspending", "resuming"}, state)
	}
	return transition != "" || active(item.State) || active(detail.State) || (item.PID != nil && *item.PID > 0) || (detail.Directory != "" && reims.HasSuspendState(detail.Directory))
}

// 安装驱动前核对所有虚拟机；切换单台网络无需中断其他虚拟机。
func (a *App) networkRunningVMs(ctx context.Context) ([]string, error) {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return nil, networkmsg.Error("vm_list_check", err)
	}
	list, err := svc.List(ctx)
	if err != nil {
		return nil, networkmsg.Error("vm_list_check", err)
	}
	running := []string{}
	a.mu.Lock()
	for _, vm := range list {
		if networkVMRunning(reims.VMListItem{State: vm.State, PID: vm.PID}, reims.VMDetail{Directory: vm.Directory}, a.vm.transitions[vm.Ref().Key()]) {
			running = append(running, vm.Name)
		}
	}
	a.mu.Unlock()
	sort.Strings(running)
	return running, nil
}

// This preflight queries host resources, not a particular guest runtime.
func (a *App) GetVMNetworkPlan(name, mode, uplink string) (result VMNetworkPlan, err error) {
	defer a.localizeNetworkError(&err)
	if mode != "bridge" && mode != "nat" && mode != "off" && mode != "provider" {
		return result, networkmsg.Error("mode_invalid", nil)
	}
	if name == "" {
		return result, networkmsg.Error("vm_name_missing", nil)
	}
	if mode == "provider" {
		_, err = a.requireNetworkProvider(uplink)
		return VMNetworkPlan{NpcapInstalled: packetbridge.Available() == nil, RunningVMs: []string{}}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 30*time.Second)
	defer cancel()
	if mode == "bridge" {
		adapters, err := packetbridge.ListAdapters(ctx)
		if err != nil {
			return result, err
		}
		if _, err := selectPacketUplink(adapters, uplink); err != nil {
			return result, err
		}
	}
	if mode == "bridge" && !a.npcapPluginEnabled() {
		return result, networkmsg.Error("plugin_disabled", nil)
	}
	result.NpcapInstalled = packetbridge.Available() == nil
	result.RunningVMs = []string{}
	if !result.NpcapInstalled {
		result.RunningVMs, err = a.networkRunningVMs(ctx)
	}
	return result, err
}

func clearManagedNetworkLedger(vmDir string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	ledger, err := plugin.LoadArgLedger(vmDir)
	if err != nil || ledger == nil || len(ledger.Owners) == 0 {
		return
	}
	changed := false
	if _, ok := ledger.Owners[builtin.IDNpcapBridge]; ok {
		delete(ledger.Owners, builtin.IDNpcapBridge)
		changed = true
	}
	if frags, ok := ledger.Owners[builtin.IDGuestTools]; ok {
		kept := frags[:0]
		for _, f := range frags {
			if f.Key == "guest-tools-network" {
				changed = true
				continue
			}
			kept = append(kept, f)
		}
		if len(kept) == 0 {
			delete(ledger.Owners, builtin.IDGuestTools)
		} else {
			ledger.Owners[builtin.IDGuestTools] = kept
		}
	}
	if changed {
		if err := plugin.SaveArgLedger(vmDir, ledger); err != nil {
			log.Printf("[app] save plugin arg ledger failed (%s): %v", vmDir, err)
		}
	}
}

func resolveVMNetworkMAC(ctx context.Context, c networkControlClient, d reims.VMDetail) (string, error) {
	if mac, err := reims.ReadVMNetworkMAC(d.Directory); err == nil {
		return mac, nil
	}
	if c == nil {
		return "", networkmsg.Error("args_mac_missing", nil)
	}
	command, err := c.CommandText(ctx, d.Name)
	if err != nil {
		return "", err
	}
	return reims.MainNetworkMAC(command)
}

func selectPacketUplink(adapters []packetbridge.Adapter, guid string) (packetbridge.Adapter, error) {
	for _, adapter := range adapters {
		if guid != "" && adapterGUIDKey(adapter.GUID) == adapterGUIDKey(guid) && adapter.Status == "Up" {
			return adapter, nil
		}
	}
	return packetbridge.Adapter{}, networkmsg.Error("physical_uplink_select", nil)
}

func (a *App) ensurePacketBridge(d reims.VMDetail, adapter packetbridge.Adapter, mac, socketPath string, port int) (*packetbridge.Bridge, error) {
	cfgCopy := a.runtimeConfig()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return nil, err
	}
	name := d.Name
	a.net.packetMu.Lock()
	defer a.net.packetMu.Unlock()
	if a.net.packetBridgesStopped {
		return nil, networkmsg.Error("plugin_disabled", nil)
	}
	if a.net.packetBridges == nil {
		a.net.packetBridges = map[string]*packetbridge.Bridge{}
	}
	socketPath = normalizeSocketPath(socketPath)
	if existing := a.net.packetBridges[name]; existing != nil {
		cfg := existing.Config()
		sameWireless := cfg.Wireless != nil && *cfg.Wireless == adapter.Wireless
		if adapterGUIDKey(cfg.AdapterGUID) == adapterGUIDKey(adapter.GUID) &&
			sameWireless &&
			cfg.GuestMAC == mac &&
			sameSocketPath(cfg.SocketPath, socketPath) &&
			cfg.Port == port &&
			cfg.VMDir == d.Directory &&
			cfg.QEMUPath == active.QemuPath() {
			return existing, nil
		}
		existing.Close()
		delete(a.net.packetBridges, name)
	}
	wireless := adapter.Wireless
	bridge, err := packetbridge.Open(packetbridge.Config{
		AdapterGUID:  adapter.GUID,
		AdapterIndex: adapter.Index,
		GuestMAC:     mac,
		Port:         port,
		SocketPath:   socketPath,
		VMDir:        d.Directory,
		QEMUPath:     active.QemuPath(),
		Wireless:     &wireless,
	})
	if err != nil {
		return nil, err
	}
	a.net.packetBridges[name] = bridge
	return bridge, nil
}

func (a *App) preparePacketNetwork(ctx context.Context, c networkControlClient, d reims.VMDetail, record reims.NetworkRecord, preserveExisting bool) error {
	if record.Corrupt {
		return networkmsg.Error("record_invalid", nil)
	}
	if record.Pending {
		return networkmsg.Error("packet_pending", nil)
	}
	var (
		sockPath string
		port     int
		mac      string
		err      error
	)
	if preserveExisting {
		if err := requireExistingUnixNetwork(d); err != nil {
			return err
		}
		sockPath = normalizeSocketPath(reims.PacketBridgeSocket(d.ExtraArgs))
		port = reims.PacketBridgePort(d.ExtraArgs)
		if sockPath == "" && port == 0 {
			return networkmsg.Error("packet_pending", nil)
		}
		mac, err = reims.SavedBridgeMAC(d.ExtraArgs)
		if err != nil {
			return err
		}
	} else {
		sockPath = normalizeSocketPath(record.SocketPath)
		if sockPath == "" {
			sockPath = reims.VMUnixSocketPath(d.Directory, a.tempDir(), d.Name, "bridge.sock")
		}
		if !sameSocketPath(record.SocketPath, sockPath) || record.Mode != "bridge" || record.PacketPort != 0 {
			updated := reims.NetworkRecord{
				Version:    1,
				Mode:       "bridge",
				SocketPath: sockPath,
				UplinkGUID: record.UplinkGUID,
			}
			if err := reims.SaveNetworkRecord(d.Directory, updated); err != nil {
				return err
			}
		}
	}
	adapters, err := packetbridge.ListAdapters(ctx)
	if err != nil {
		return err
	}
	adapter, err := selectPacketUplink(adapters, record.UplinkGUID)
	if err != nil {
		return err
	}
	if !preserveExisting {
		mac, err = resolveVMNetworkMAC(ctx, c, d)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = a.ensurePacketBridge(d, adapter, mac, sockPath, port)
	return err
}

func (a *App) registerExistingPacketBridges(ctx context.Context) {
	if ctx.Err() != nil || !a.npcapPluginEnabled() {
		return
	}
	c, err := a.client()
	if err != nil {
		return
	}
	vms, err := c.List(ctx)
	if err != nil {
		return
	}
	for _, vm := range vms {
		if ctx.Err() != nil {
			return
		}
		if vm.State != "running" {
			continue
		}
		d, err := c.Show(ctx, vm.Name)
		if err != nil {
			continue
		}
		record, err := reims.ReadNetworkRecord(d.Directory)
		if err == nil {
			err = record.CheckManagedBridge(d.ExtraArgs)
		}
		// A plugin serves provider channels; the provider sync attaches them.
		if err == nil && (record.Mode == "provider" || (reims.PacketBridgeSocket(d.ExtraArgs) == "" && reims.PacketBridgePort(d.ExtraArgs) == 0)) {
			continue
		}
		if err == nil {
			err = a.preparePacketNetwork(ctx, c, d, record, true)
		}
		if err != nil {
			a.emitVMLog(vm.Name, networkmsg.Text(a.locale(), "log.packet_restore_failed")+" "+networkmsg.Localize(err, a.locale()).Error())
		}
	}
}

// checkLiveMacOSVMsStopped re-verifies live VM power/suspend state directly
// against the source data folder while holding the final cross-process
// migration locks (after plugins were shut down in Phase 2), covering Reims
// vGPU, built-in Stambha, and native Apple VZ inventories.
func (a *App) checkLiveMacOSVMsStopped(ctx context.Context, loc i18n.Locale, cfg *config.Config, prevVMs []driver.VMInfo) error {
	for _, vm := range prevVMs {
		if vm.Directory != "" && reims.HasSuspendState(vm.Directory) {
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
		}
	}
	// Check every built-in VM inventory (including native apple-vz) so VMs
	// started directly by CLI between Phase 1 and Phase 3 cannot be relocated
	// while running or in an unverified state.
	for _, inv := range guest.VMInventories() {
		if inv.DriverID == guest.IDDriver {
			active, err := rt.ResolveActive(cfg)
			if err == nil && active != nil {
				listCtx, cancel := context.WithTimeout(ctx, quitVMTimeout)
				vms, lerr := reims.NewClient(cfg, *active).List(listCtx)
				cancel()
				if lerr != nil {
					return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, lerr)
				}
				for _, vm := range vms {
					if vm.State != "stopped" || (vm.PID != nil && *vm.PID > 0) || (vm.Dir != "" && reims.HasSuspendState(vm.Dir)) {
						return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
					}
				}
				continue
			}
		}
		vms, err := inv.List(cfg.DataRoot)
		if err != nil {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
		}
		for _, vm := range vms {
			if vm.State != "stopped" || (vm.PID != nil && *vm.PID > 0) || (vm.Directory != "" && reims.HasSuspendState(vm.Directory)) {
				return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
			}
		}
	}
	return nil
}
