package app

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

type networkControlClient interface {
	List(context.Context) ([]reims.VMListItem, error)
	Show(context.Context, string) (reims.VMDetail, error)
	CommandText(context.Context, string) (string, error)
	Set(context.Context, reims.SetOpts, io.Writer, io.Writer) error
}

type networkVMState struct {
	Detail     reims.VMDetail
	Record     networkRecord
	UplinkGUID string
	Running    bool
}

type VMNetworkPlan struct {
	NpcapInstalled    bool     `json:"npcap_installed"`
	Backend           string   `json:"backend"`
	NativeAvailable   bool     `json:"native_available"`
	NativeReason      string   `json:"native_reason"`
	MigrationRequired bool     `json:"migration_required"`
	MigrationVMs      []string `json:"migration_vms"`
	RunningVMs        []string `json:"running_vms"`
}

func adapterGUIDKey(guid string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(guid), "{}"))
}

func networkAdapter(adapters []networkbridge.Adapter, guid string) networkbridge.Adapter {
	for _, adapter := range adapters {
		if adapterGUIDKey(adapter.GUID) == adapterGUIDKey(guid) && guid != "" {
			return adapter
		}
	}
	return networkbridge.Adapter{}
}

func usesPacketNetwork(vm networkVMState) bool {
	return reims.PacketBridgePort(vm.Detail.ExtraArgs) > 0
}

func nativeNetworkTap(vm networkVMState) string {
	if vm.Detail.NetworkMode == "bridge" && !usesPacketNetwork(vm) {
		return vm.Detail.BridgeTap
	}
	return ""
}

// 出口按虚拟机实际配置统计，已迁到 Npcap 的网络不因出口减少自动迁回原生桥。
func planVMNetwork(states []networkVMState, report networkbridge.Report, name, mode, uplink string, selection ...string) (VMNetworkPlan, error) {
	plan := VMNetworkPlan{Backend: "native", MigrationVMs: []string{}, RunningVMs: []string{}}
	backend := ""
	if len(selection) > 0 {
		backend = selection[0]
	}
	if backend != "" && backend != "native" && backend != "packet" {
		return plan, fmt.Errorf("不支持的桥接后端")
	}
	if mode != "bridge" {
		backend = ""
	}
	active := map[string]bool{}
	wireless := false
	found := false
	var nativeNames []string
	var packetNames []string
	var cleanupNames []string
	for _, vm := range states {
		if vm.Running {
			plan.RunningVMs = append(plan.RunningVMs, vm.Detail.Name)
		}
		if nativeNetworkTap(vm) != "" {
			nativeNames = append(nativeNames, vm.Detail.Name)
		}
		if usesPacketNetwork(vm) {
			packetNames = append(packetNames, vm.Detail.Name)
		}
		for _, tap := range []string{vm.Detail.BridgeTap, vm.Record.TapName, networkbridge.TapName(vm.Detail.Directory)} {
			for _, adapter := range report.Adapters {
				if tap != "" && adapter.Tap && adapter.Name == tap && !slices.Contains(cleanupNames, vm.Detail.Name) {
					cleanupNames = append(cleanupNames, vm.Detail.Name)
				}
			}
		}
		nextMode, nextUplink := vm.Detail.NetworkMode, vm.UplinkGUID
		if vm.Detail.Name == name {
			found = true
			nextMode = mode
			if mode == "bridge" {
				nextUplink = uplink
			}
		}
		if nextMode != "bridge" {
			continue
		}
		adapter := networkAdapter(report.Adapters, nextUplink)
		if !adapter.Physical {
			return plan, fmt.Errorf("无法确定虚拟机 %s 的物理出口，先检查网络设置", vm.Detail.Name)
		}
		active[adapterGUIDKey(adapter.GUID)] = true
		wireless = wireless || adapter.Wireless
		if adapter.Wireless || usesPacketNetwork(vm) || vm.Record.Backend == "packet" {
			plan.Backend = "packet"
		}
		plan.MigrationVMs = append(plan.MigrationVMs, vm.Detail.Name)
	}
	if !found {
		return plan, fmt.Errorf("找不到待配置的虚拟机")
	}
	if len(active) > 1 {
		plan.Backend = "packet"
	}
	// 其他应用占有原生桥时，新出口也使用 Npcap，但不接管或删除其他应用的桥。
	foreignBridge := false
	if mode == "bridge" {
		adapter := networkAdapter(report.Adapters, uplink)
		for _, other := range report.Adapters {
			if other.Bridge && !adapter.Bridged {
				plan.Backend = "packet"
				foreignBridge = true
			}
		}
	}
	switch {
	case len(active) != 1:
		plan.NativeReason = "只有所有桥接虚拟机使用同一张有线网卡时，才能迁移到 Windows 网桥"
	case wireless:
		plan.NativeReason = "WLAN 使用 Npcap 转发，不提供原生网桥迁移"
	case foreignBridge:
		plan.NativeReason = "其他出口已有原生网桥，无法迁移到所选出口"
	default:
		plan.NativeAvailable = true
	}
	if backend == "native" {
		if !plan.NativeAvailable {
			return plan, fmt.Errorf("%s", plan.NativeReason)
		}
		plan.Backend = "native"
	} else if backend == "packet" {
		plan.Backend = "packet"
	}
	plan.MigrationRequired = plan.Backend == "packet" && (len(nativeNames) > 0 || len(cleanupNames) > 0)
	if backend == "native" && len(packetNames) > 0 {
		plan.MigrationRequired = true
	}
	if plan.MigrationRequired {
		additional := nativeNames
		if plan.Backend == "packet" {
			additional = append(slices.Clone(nativeNames), cleanupNames...)
		}
		for _, cleanup := range additional {
			if !slices.Contains(plan.MigrationVMs, cleanup) {
				plan.MigrationVMs = append(plan.MigrationVMs, cleanup)
			}
		}
	}
	if !plan.MigrationRequired {
		plan.MigrationVMs = []string{}
	}
	sort.Strings(plan.MigrationVMs)
	sort.Strings(plan.RunningVMs)
	return plan, nil
}

func requireNetworkMigrationStopped(states []networkVMState) error {
	var running []string
	for _, vm := range states {
		if vm.Running {
			running = append(running, vm.Detail.Name)
		}
	}
	if len(running) == 0 {
		return nil
	}
	sort.Strings(running)
	return fmt.Errorf("网络迁移或驱动安装前，先关闭运行中或正在启停的虚拟机；已挂起的请先恢复并关机或丢弃挂起状态：%s", strings.Join(running, "、"))
}

func networkVMRunning(item reims.VMListItem, detail reims.VMDetail, transition string) bool {
	active := func(state string) bool {
		return slices.Contains([]string{"running", "starting", "stopping", "paused", "suspended", "suspending", "resuming"}, state)
	}
	return transition != "" || active(item.State) || active(detail.State) || (item.PID != nil && *item.PID > 0) || (detail.Directory != "" && reims.HasSuspendState(detail.Directory))
}

func (a *App) networkStates(ctx context.Context, c networkControlClient, report networkbridge.Report) ([]networkVMState, error) {
	list, err := c.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("无法核对全部虚拟机状态，已停止网络迁移：%w", err)
	}
	a.mu.Lock()
	transitions := make(map[string]string, len(a.transitions))
	for name, value := range a.transitions {
		transitions[name] = value
	}
	a.mu.Unlock()
	states := make([]networkVMState, 0, len(list))
	for _, item := range list {
		detail, err := c.Show(ctx, item.Name)
		if err != nil {
			return nil, fmt.Errorf("无法核对虚拟机 %s 的网络，已停止迁移", item.Name)
		}
		record, err := readNetworkRecord(detail.Directory)
		if err != nil {
			return nil, err
		}
		vm := networkVMState{Detail: detail, Record: record, UplinkGUID: record.UplinkGUID,
			Running: networkVMRunning(item, detail, transitions[item.Name])}
		if nativeNetworkTap(vm) != "" {
			if record.Pending && record.PreviousUplinkGUID != "" {
				vm.UplinkGUID = record.PreviousUplinkGUID
			}
			if vm.UplinkGUID == "" {
				var bridgeGUID string
				for _, adapter := range report.Adapters {
					if adapter.Tap && adapter.Name == detail.BridgeTap {
						bridgeGUID = adapter.BridgeGUID
					}
				}
				for _, adapter := range report.Adapters {
					if bridgeGUID != "" && adapter.Physical && adapter.Bridged && adapter.Status == "Up" && adapterGUIDKey(adapter.BridgeGUID) == adapterGUIDKey(bridgeGUID) {
						if vm.UplinkGUID != "" {
							return nil, fmt.Errorf("虚拟机 %s 所在网桥有多个活跃出口，先检查成员关系", detail.Name)
						}
						vm.UplinkGUID = adapter.GUID
					}
				}
			}
		}
		states = append(states, vm)
	}
	sort.Slice(states, func(i, j int) bool { return states[i].Detail.Name < states[j].Detail.Name })
	return states, nil
}

// 只读预览与真正应用共享规划，前端只作提示，后端始终重新检查关机条件。
func (a *App) GetVMNetworkPlan(name, mode, uplink string) (VMNetworkPlan, error) {
	return a.GetVMNetworkPlanForBackend(name, mode, uplink, "")
}

func (a *App) GetVMNetworkPlanForBackend(name, mode, uplink, backend string) (VMNetworkPlan, error) {
	if mode != "bridge" && mode != "nat" && mode != "off" {
		return VMNetworkPlan{}, fmt.Errorf("不支持的网络模式")
	}
	c, err := a.client()
	if err != nil {
		return VMNetworkPlan{}, err
	}
	report, err := networkbridge.Inspect(a.baseCtx(), "", 0)
	if err != nil {
		return VMNetworkPlan{}, err
	}
	states, err := a.networkStates(a.baseCtx(), c, report)
	if err != nil {
		return VMNetworkPlan{}, err
	}
	if name == "" {
		return VMNetworkPlan{}, fmt.Errorf("先填写虚拟机名称")
	}
	if !slices.ContainsFunc(states, func(vm networkVMState) bool { return vm.Detail.Name == name }) {
		states = append(states, networkVMState{Detail: reims.VMDetail{Name: name, NetworkMode: "nat", State: "stopped"}})
	}
	plan, err := planVMNetwork(states, report, name, mode, uplink, backend)
	// 预览仍返回当前可用方案；真正应用不会接受不满足条件的原生迁移。
	if backend == "native" && !plan.NativeAvailable && plan.NativeReason != "" {
		plan, err = planVMNetwork(states, report, name, mode, uplink)
	}
	if err == nil {
		plan.NpcapInstalled = packetbridge.Available() == nil
		journal, readErr := a.readNetworkMigration()
		if readErr != nil {
			return plan, readErr
		}
		if journal != nil && journal.Phase != "committed" {
			plan.MigrationRequired = true
			plan.Backend = journal.Backend
			if plan.Backend == "" {
				plan.Backend = "packet"
			}
			plan.MigrationVMs = plan.MigrationVMs[:0]
			for _, vm := range journal.VMs {
				plan.MigrationVMs = append(plan.MigrationVMs, vm.Name)
			}
		}
	}
	return plan, err
}
