//go:build windows

package networkbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/text/encoding/simplifiedchinese"
)

type nativeHost struct {
	ctx context.Context
	w   *wmiClient
}

func systemCommand(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", name), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if output, err := cmd.CombinedOutput(); err != nil {
		if !utf8.Valid(output) {
			if decoded, decodeErr := simplifiedchinese.GB18030.NewDecoder().Bytes(output); decodeErr == nil {
				output = decoded
			}
		}
		detail := strings.TrimSpace(string(output))
		if len(detail) > 600 {
			detail = detail[:600]
		}
		return fmt.Errorf("Windows %s 操作失败：%w（%s）", name, err, detail)
	}
	return nil
}
func (h *nativeHost) adapters() ([]Adapter, error) {
	rows, err := h.w.query("MSFT_NetAdapter", "", "Name", "InterfaceGuid", "InterfaceIndex", "InterfaceDescription", "HardwareInterface", "InterfaceOperationalStatus", "TransmitLinkSpeed", "NdisPhysicalMedium")
	if err != nil {
		return nil, err
	}
	bindings, err := h.w.query("MSFT_NetAdapterBindingSettingData", "ComponentID='ms_implat'", "InterfaceDescription", "Enabled")
	if err != nil {
		return nil, err
	}
	bridged := map[string]bool{}
	for _, row := range bindings {
		bridged[stringValue(row["InterfaceDescription"])] = boolean(row["Enabled"])
	}
	var adapters []Adapter
	for _, row := range rows {
		description := stringValue(row["InterfaceDescription"])
		a := Adapter{GUID: stringValue(row["InterfaceGuid"]), Name: stringValue(row["Name"]), Description: description, Physical: boolean(row["HardwareInterface"]), Tap: strings.Contains(description, "TAP-Windows"), Bridge: strings.Contains(description, "Multiplexor"), Index: number(row["InterfaceIndex"]), Bridged: bridged[description], Status: "Disconnected"}
		a.Wireless = number(row["NdisPhysicalMedium"]) == 9 || number(row["NdisPhysicalMedium"]) == 1
		if a.GUID == "" || (!a.Physical && !a.Tap && !a.Bridge) {
			continue
		}
		if number(row["InterfaceOperationalStatus"]) == 1 {
			a.Status = "Up"
		}
		speed, _ := strconv.ParseFloat(stringValue(row["TransmitLinkSpeed"]), 64)
		if speed >= 1e9 {
			a.Speed = fmt.Sprintf("%.0f Gbps", speed/1e9)
		} else {
			a.Speed = fmt.Sprintf("%.0f Mbps", speed/1e6)
		}
		adapters = append(adapters, a)
	}
	bridges := bridgeAdapters(adapters)
	for i := range adapters {
		if !adapters[i].Bridged || adapters[i].Bridge {
			continue
		}
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\NdisImPlatform\Parameters\Adapters\`+adapters[i].GUID, registry.QUERY_VALUE)
		if err == nil {
			upper, _, readErr := key.GetStringsValue("UpperBindings")
			key.Close()
			if readErr == nil && len(upper) == 1 && findAdapter(bridges, upper[0]).GUID != "" {
				adapters[i].BridgeGUID = upper[0]
			}
		}
		// 旧版系统没有该只读映射时，仅在全机恰好一个桥时回退。
		if adapters[i].BridgeGUID == "" && len(bridges) == 1 {
			adapters[i].BridgeGUID = bridges[0].GUID
		}
		if adapters[i].BridgeGUID == "" {
			return nil, fmt.Errorf("无法确定网卡所属网桥，已停止跨网桥操作")
		}
	}
	return adapters, nil
}
func (h *nativeHost) bridgeCommand(args ...string) error {
	if len(args) > 0 && args[0] == "create" {
		adapters, err := h.adapters()
		if err != nil {
			return err
		}
		if len(bridgeAdapters(adapters)) > 0 {
			return fmt.Errorf("Windows 已有原生网桥，不能安全创建独立网桥；选择已有出口，或让原网桥的其他虚拟机退出桥接")
		}
	}
	if err := systemCommand(h.ctx, "netsh.exe", append([]string{"bridge"}, args...)...); err != nil {
		return fmt.Errorf("Windows 网桥命令失败：%w", err)
	}
	// NDIS 设备枚举与绑定更新异步完成。
	return waitContext(h.ctx, 1500*time.Millisecond)
}
func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (h *nativeHost) bindingRows(a Adapter) ([]wmiRow, error) {
	return h.w.query("MSFT_NetAdapterBindingSettingData", "InterfaceDescription="+wql(a.Description), "ComponentID", "Enabled")
}

func staticDNS(guid string, v6 bool) ([]string, error) {
	service := "Tcpip"
	if v6 {
		service = "Tcpip6"
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+service+`\Parameters\Interfaces\`+guid, registry.QUERY_VALUE)
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer key.Close()
	value, _, err := key.GetStringValue("NameServer")
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(value, func(c rune) bool { return c == ',' || c == ';' || c == ' ' }), nil
}
func (h *nativeHost) snapshot(a Adapter) (adapterSnapshot, error) {
	saved := adapterSnapshot{GUID: a.GUID, Bindings: map[string]bool{}}
	rows, err := h.w.query("MSFT_NetIPInterface", fmt.Sprintf("InterfaceIndex=%d", a.Index), "AddressFamily", "Dhcp", "InterfaceMetric", "AutomaticMetric", "RouterDiscovery", "NlMtu")
	if err != nil {
		return saved, err
	}
	for _, row := range rows {
		family := number(row["AddressFamily"])
		dns, err := staticDNS(a.GUID, family == 23)
		if err != nil {
			return saved, err
		}
		saved.Families = append(saved.Families, ipFamily{Family: family, DHCP: number(row["Dhcp"]), AutomaticMetric: number(row["AutomaticMetric"]), Metric: number(row["InterfaceMetric"]), RouterDiscovery: number(row["RouterDiscovery"]), MTU: number(row["NlMtu"]), DNS: dns})
	}
	addresses, err := h.w.query("MSFT_NetIPAddress", fmt.Sprintf("InterfaceIndex=%d AND PrefixOrigin=1", a.Index), "IPAddress", "PrefixLength", "SkipAsSource")
	if err != nil {
		return saved, err
	}
	for _, row := range addresses {
		address := stringValue(row["IPAddress"])
		if strings.HasPrefix(strings.ToLower(address), "fe80:") {
			continue
		}
		saved.Addresses = append(saved.Addresses, ipAddress{Address: address, Prefix: number(row["PrefixLength"]), SkipAsSource: boolean(row["SkipAsSource"])})
	}
	routes, err := h.w.query("MSFT_NetRoute", fmt.Sprintf("InterfaceIndex=%d AND Protocol=3", a.Index), "DestinationPrefix", "NextHop", "RouteMetric")
	if err != nil {
		return saved, err
	}
	for _, row := range routes {
		saved.Routes = append(saved.Routes, ipRoute{Prefix: stringValue(row["DestinationPrefix"]), NextHop: stringValue(row["NextHop"]), Metric: number(row["RouteMetric"])})
	}
	bindings, err := h.bindingRows(a)
	if err != nil {
		return saved, err
	}
	for _, row := range bindings {
		component := stringValue(row["ComponentID"])
		if component == "ms_tcpip" || component == "ms_tcpip6" {
			saved.Bindings[component] = boolean(row["Enabled"])
		}
	}
	return saved, nil
}

func (h *nativeHost) restore(saved adapterSnapshot, a Adapter) error {
	latest, err := h.adapters()
	if err != nil {
		return err
	}
	a = findAdapter(latest, a.GUID)
	if a.GUID == "" {
		return fmt.Errorf("原物理网卡暂不可用，恢复记录已保留")
	}
	bindings, err := h.bindingRows(a)
	if err != nil {
		return err
	}
	for _, row := range bindings {
		if enabled, ok := saved.Bindings[stringValue(row["ComponentID"])]; ok && enabled != boolean(row["Enabled"]) {
			method := "Disable"
			if enabled {
				method = "Enable"
			}
			if err := h.w.method(row, method, nil); err != nil {
				return err
			}
		}
	}
	if err := waitContext(h.ctx, 500*time.Millisecond); err != nil {
		return err
	}
	// 配置接口与手动地址使用 CIM；命令只接收独立 argv，不经过 shell。
	rows, err := h.w.query("MSFT_NetIPInterface", fmt.Sprintf("InterfaceIndex=%d", a.Index), "AddressFamily")
	if err != nil {
		return err
	}
	currentBefore, err := h.snapshot(a)
	if err != nil {
		return err
	}
	for _, family := range saved.Families {
		component := "ms_tcpip"
		if family.Family == 23 {
			component = "ms_tcpip6"
		}
		if !saved.Bindings[component] {
			continue
		}
		found := false
		for _, row := range rows {
			if number(row["AddressFamily"]) == family.Family {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("IP 协议绑定尚未恢复，稍后点修复重试")
		}
		proto := "ipv4"
		if family.Family == 23 {
			proto = "ipv6"
		}
		if family.Family == 2 {
			currentDHCP := -1
			for _, current := range currentBefore.Families {
				if current.Family == 2 {
					currentDHCP = current.DHCP
				}
			}
			args := []string{"interface", "ipv4", "set", "address", "name=" + strconv.Itoa(a.Index), "source=dhcp"}
			needsAddressChange := currentDHCP != family.DHCP
			if family.DHCP == 0 {
				var first *ipAddress
				for i := range saved.Addresses {
					if !strings.Contains(saved.Addresses[i].Address, ":") {
						first = &saved.Addresses[i]
						break
					}
				}
				if first == nil {
					return fmt.Errorf("静态 IPv4 备份没有地址，保留恢复记录以免覆盖现有设置")
				}
				args = []string{"interface", "ipv4", "set", "address", "name=" + strconv.Itoa(a.Index), "source=static", "address=" + first.Address, "mask=" + net.IP(net.CIDRMask(first.Prefix, 32)).String(), "gateway=none"}
				needsAddressChange = needsAddressChange || !slices.Contains(currentBefore.Addresses, *first)
			}
			if needsAddressChange {
				if err := systemCommand(h.ctx, "netsh.exe", args...); err != nil {
					return fmt.Errorf("恢复 IPv4 地址：%w", err)
				}
			}
		}
		metric := "automatic"
		if family.AutomaticMetric == 0 {
			metric = strconv.Itoa(family.Metric)
		}
		args := []string{"interface", proto, "set", "interface", "interface=" + strconv.Itoa(a.Index), "metric=" + metric}
		if family.MTU > 0 {
			args = append(args, "mtu="+strconv.Itoa(family.MTU))
		}
		if family.Family == 23 {
			discovery := "disabled"
			if family.RouterDiscovery == 1 {
				discovery = "enabled"
			} else if family.RouterDiscovery == 2 {
				discovery = "dhcp"
			}
			args = append(args, "routerdiscovery="+discovery)
		}
		if err := systemCommand(h.ctx, "netsh.exe", args...); err != nil {
			return fmt.Errorf("恢复 IP 接口参数：%w", err)
		}
		params := []string{"interface", proto, "set", "dnsservers", "name=" + strconv.Itoa(a.Index), "source=dhcp"}
		if len(family.DNS) > 0 {
			params = []string{"interface", proto, "set", "dnsservers", "name=" + strconv.Itoa(a.Index), "source=static", "address=" + family.DNS[0], "validate=no"}
		}
		if err := systemCommand(h.ctx, "netsh.exe", params...); err != nil {
			return fmt.Errorf("恢复 DNS：%w", err)
		}
		for i, dns := range family.DNS {
			if i == 0 {
				continue
			}
			if err := systemCommand(h.ctx, "netsh.exe", "interface", proto, "add", "dnsservers", "name="+strconv.Itoa(a.Index), "address="+dns, "index="+strconv.Itoa(i+1), "validate=no"); err != nil {
				return err
			}
		}
	}
	current, err := h.snapshot(a)
	if err != nil {
		return err
	}
	for _, address := range current.Addresses {
		if slices.Contains(saved.Addresses, address) {
			continue
		}
		proto := "ipv4"
		if strings.Contains(address.Address, ":") {
			proto = "ipv6"
		}
		if err := systemCommand(h.ctx, "netsh.exe", "interface", proto, "delete", "address", "name="+strconv.Itoa(a.Index), "address="+address.Address); err != nil {
			return err
		}
	}
	for _, address := range saved.Addresses {
		if slices.Contains(current.Addresses, address) {
			continue
		}
		proto := "ipv4"
		if strings.Contains(address.Address, ":") {
			proto = "ipv6"
		}
		args := []string{"interface", proto, "add", "address", strconv.Itoa(a.Index), address.Address + "/" + strconv.Itoa(address.Prefix)}
		if proto == "ipv4" {
			args = []string{"interface", proto, "add", "address", "name=" + strconv.Itoa(a.Index), "address=" + address.Address, "mask=" + net.IP(net.CIDRMask(address.Prefix, 32)).String()}
		}
		if address.SkipAsSource {
			args = append(args, "skipassource=true")
		}
		if err := systemCommand(h.ctx, "netsh.exe", args...); err != nil {
			return err
		}
	}
	for _, route := range current.Routes {
		if slices.Contains(saved.Routes, route) {
			continue
		}
		proto := "ipv4"
		if strings.Contains(route.Prefix, ":") {
			proto = "ipv6"
		}
		if err := systemCommand(h.ctx, "netsh.exe", "interface", proto, "delete", "route", "prefix="+route.Prefix, "interface="+strconv.Itoa(a.Index), "nexthop="+route.NextHop); err != nil {
			return err
		}
	}
	for _, route := range saved.Routes {
		if slices.Contains(current.Routes, route) {
			continue
		}
		proto := "ipv4"
		if strings.Contains(route.Prefix, ":") {
			proto = "ipv6"
		}
		if err := systemCommand(h.ctx, "netsh.exe", "interface", proto, "add", "route", "prefix="+route.Prefix, "interface="+strconv.Itoa(a.Index), "nexthop="+route.NextHop, "metric="+strconv.Itoa(route.Metric)); err != nil {
			return err
		}
	}
	return nil
}

func verifySignature(path string) error {
	fileName, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	file := windows.WinTrustFileInfo{Size: uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})), FilePath: fileName}
	data := windows.WinTrustData{Size: uint32(unsafe.Sizeof(windows.WinTrustData{})), UIChoice: windows.WTD_UI_NONE, UnionChoice: windows.WTD_CHOICE_FILE, FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&file), StateAction: windows.WTD_STATEACTION_VERIFY}
	err = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	return err
}

func (h *nativeHost) createTap(name, dir string) (Adapter, error) {
	if dir == "" {
		return Adapter{}, fmt.Errorf("缺少已验证的 TAP 驱动包")
	}
	for _, file := range []string{"tap0901.sys", "tap0901.cat"} {
		if err := verifySignature(filepath.Join(dir, file)); err != nil {
			return Adapter{}, fmt.Errorf("TAP 文件数字签名校验失败：%w", err)
		}
	}
	before, err := h.adapters()
	if err != nil {
		return Adapter{}, err
	}
	// 只预存驱动，不加 /install；批量安装会使其他虚拟机已打开的 TAP 句柄失效。
	if err := systemCommand(h.ctx, "pnputil.exe", "/add-driver", filepath.Join(dir, "OemVista.inf")); err != nil {
		return Adapter{}, err
	}
	if err := installTapDevice(); err != nil {
		return Adapter{}, err
	}
	_ = waitContext(h.ctx, 2*time.Second)
	after, err := h.adapters()
	if err != nil {
		return Adapter{}, err
	}
	var added []Adapter
	for _, a := range after {
		if a.Tap && findAdapter(before, a.GUID).GUID == "" {
			added = append(added, a)
		}
	}
	if len(added) != 1 {
		return Adapter{}, fmt.Errorf("未唯一识别到新增 TAP，已停止重复安装")
	}
	tap := added[0]
	rows, err := h.w.query("MSFT_NetAdapter", "InterfaceGuid="+wql(tap.GUID), "Name")
	if err != nil {
		return tap, err
	}
	if len(rows) != 1 {
		return tap, fmt.Errorf("无法定位新增 TAP")
	}
	if err := h.w.method(rows[0], "Rename", map[string]any{"NewName": name}); err != nil {
		return tap, err
	}
	tap.Name = name
	if err := h.restoreExistingBindings(before); err != nil {
		return tap, err
	}
	return tap, nil
}
func (h *nativeHost) removeTap(a Adapter) error {
	rows, err := h.w.query("MSFT_NetAdapter", "InterfaceGuid="+wql(a.GUID), "PNPDeviceID")
	if err != nil {
		return err
	}
	if len(rows) != 1 || !a.Tap {
		return fmt.Errorf("无法安全定位要移除的 TAP")
	}
	return systemCommand(h.ctx, "pnputil.exe", "/remove-device", stringValue(rows[0]["PNPDeviceID"]))
}
func (h *nativeHost) media(a Adapter) ([]string, error) {
	rows, err := h.w.query("MSFT_NetAdapterAdvancedPropertySettingData", "InterfaceDescription="+wql(a.Description)+" AND RegistryKeyword='MediaStatus'", "RegistryValue")
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return stringList(rows[0]["RegistryValue"]), nil
}
func (h *nativeHost) restart(a Adapter) error {
	before, err := h.adapters()
	if err != nil {
		return err
	}
	rows, err := h.w.query("MSFT_NetAdapter", "InterfaceGuid="+wql(a.GUID), "PNPDeviceID")
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return fmt.Errorf("网卡已消失")
	}
	if err := systemCommand(h.ctx, "pnputil.exe", "/restart-device", stringValue(rows[0]["PNPDeviceID"])); err != nil {
		return err
	}
	return h.restoreExistingBindings(before)
}

func (h *nativeHost) restoreExistingBindings(before []Adapter) error {
	if err := waitContext(h.ctx, 1500*time.Millisecond); err != nil {
		return err
	}
	after, err := h.adapters()
	if err != nil {
		return err
	}
	for _, original := range before {
		if !original.Bridged || original.BridgeGUID == "" {
			continue
		}
		now := findAdapter(after, original.GUID)
		if now.GUID != "" && !now.Bridged && findAdapter(after, original.BridgeGUID).GUID != "" {
			if err := h.bridgeCommand("add", original.GUID, "to", original.BridgeGUID); err != nil {
				return fmt.Errorf("驱动重载后恢复原桥成员失败：%w", err)
			}
		}
	}
	return nil
}

// 高级属性的注册表存储位置由 NetCfgInstanceId 精确匹配，禁止按显示名称写入。
func setAdvancedProperty(a Adapter, keyword string, values []string) error {
	root, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Class\{4d36e972-e325-11ce-bfc1-08002be10318}`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return err
	}
	defer root.Close()
	names, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		key, err := registry.OpenKey(root, name, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			continue
		}
		guid, _, err := key.GetStringValue("NetCfgInstanceId")
		if err != nil || !sameGUID(guid, a.GUID) {
			key.Close()
			continue
		}
		_, kind, err := key.GetStringValue(keyword)
		if err != nil {
			key.Close()
			return fmt.Errorf("无法读取网卡高级属性 %s", keyword)
		}
		if kind != registry.SZ || len(values) != 1 {
			key.Close()
			return fmt.Errorf("不支持的网卡高级属性类型")
		}
		err = key.SetStringValue(keyword, values[0])
		key.Close()
		return err
	}
	return fmt.Errorf("无法确定网卡驱动配置位置")
}
func (h *nativeHost) setMedia(a Adapter, values []string) error {
	rows, err := h.w.query("MSFT_NetAdapterAdvancedPropertySettingData", "InterfaceDescription="+wql(a.Description)+" AND RegistryKeyword='MediaStatus'", "RegistryValue")
	if err != nil {
		return err
	}
	if len(rows) == 0 || slices.Equal(stringList(rows[0]["RegistryValue"]), values) {
		return nil
	}
	if err := setAdvancedProperty(a, "MediaStatus", values); err != nil {
		return err
	}
	return h.restart(a)
}

func (h *nativeHost) repair(bridge Adapter, req Request) ([]string, error) {
	notes, err := h.repairConfiguration(bridge, req)
	if err != nil {
		return notes, err
	}
	// 配置项打勾不代表 NDIS 端口已接通，必须等实际上下层链路建立后才能提交虚拟机配置。
	deadline := time.Now().Add(8 * time.Second)
	for {
		adapters, err := h.adapters()
		if err != nil {
			return notes, err
		}
		tap, uplink := findTap(adapters, req.TapName), findAdapter(adapters, req.UplinkGUID)
		current := findAdapter(adapters, bridge.GUID)
		tapLinked, uplinkLinked, err := bridgePortsLinked(current, tap, uplink)
		if err != nil {
			return notes, err
		}
		if tapLinked && uplinkLinked {
			return notes, nil
		}
		if time.Now().After(deadline) {
			return notes, fmt.Errorf("%w（TAP=%v，出口=%v），虚拟机配置尚未提交", errBridgePortsUnlinked, tapLinked, uplinkLinked)
		}
		if err := waitContext(h.ctx, 500*time.Millisecond); err != nil {
			return notes, err
		}
	}
}

func (h *nativeHost) repairConfiguration(bridge Adapter, req Request) ([]string, error) {
	adapters, err := h.adapters()
	if err != nil {
		return nil, err
	}
	// 新建设备和 IP 绑定更新可能让成员暂时脱离，只修复本次指定的两个成员。
	for _, member := range []Adapter{findTap(adapters, req.TapName), findAdapter(adapters, req.UplinkGUID)} {
		if member.GUID == "" {
			return nil, fmt.Errorf("桥接成员已消失，恢复记录已保留")
		}
		if member.Bridged && !sameGUID(member.BridgeGUID, bridge.GUID) {
			return nil, fmt.Errorf("桥接成员属于其他网桥，已停止自动修改")
		}
		if !member.Bridged {
			if err := h.bridgeCommand("add", member.GUID, "to", bridge.GUID); err != nil {
				return nil, fmt.Errorf("恢复桥接成员 %s：%w", member.Name, err)
			}
		}
	}
	adapters, err = h.adapters()
	if err != nil {
		return nil, err
	}
	tap, uplink := findTap(adapters, req.TapName), findAdapter(adapters, req.UplinkGUID)
	if !tap.Bridged || !uplink.Bridged {
		return nil, fmt.Errorf("NDIS 桥绑定未完成（TAP=%v，出口=%v），恢复记录已保留", tap.Bridged, uplink.Bridged)
	}
	addresses, err := h.w.query("MSFT_NetIPAddress", fmt.Sprintf("InterfaceIndex=%d AND AddressFamily=2", bridge.Index), "IPAddress")
	if err != nil {
		return nil, err
	}
	hasIPv4 := func(rows []wmiRow) bool {
		for _, r := range rows {
			if ip := stringValue(r["IPAddress"]); ip != "" && !strings.HasPrefix(ip, "169.254.") {
				return true
			}
		}
		return false
	}
	if hasIPv4(addresses) {
		return nil, nil
	}
	interfaces, err := h.w.query("MSFT_NetIPInterface", fmt.Sprintf("InterfaceIndex=%d AND AddressFamily=2", bridge.Index), "Dhcp")
	if err != nil {
		return nil, err
	}
	if len(interfaces) == 0 || number(interfaces[0]["Dhcp"]) != 1 {
		return nil, nil
	}
	if err := waitContext(h.ctx, 4*time.Second); err != nil {
		return nil, err
	}
	addresses, err = h.w.query("MSFT_NetIPAddress", fmt.Sprintf("InterfaceIndex=%d AND AddressFamily=2", bridge.Index), "IPAddress")
	if err != nil {
		return nil, err
	}
	if hasIPv4(addresses) {
		return nil, nil
	}
	if len(req.BusyTaps) > 0 {
		return nil, fmt.Errorf("网桥尚无 IPv4；其他虚拟机仍在使用，全部停机后点修复以应用兼容设置")
	}
	keywords := []string{"*IPChecksumOffloadIPv4", "*TCPChecksumOffloadIPv4", "*TCPChecksumOffloadIPv6", "*UDPChecksumOffloadIPv4", "*UDPChecksumOffloadIPv6", "*LsoV2IPv4", "*LsoV2IPv6", "*RSS", "*VMQ", "*VMQLookaheadSplit", "*VMQVlanFiltering", "*RscIPv4", "*RscIPv6"}
	props, err := h.w.query("MSFT_NetAdapterAdvancedPropertySettingData", "InterfaceDescription="+wql(bridge.Description), "RegistryKeyword", "RegistryValue")
	if err != nil {
		return nil, err
	}
	backup := map[string][]string{}
	for _, row := range props {
		keyword := stringValue(row["RegistryKeyword"])
		if slices.Contains(keywords, keyword) {
			backup[keyword] = stringList(row["RegistryValue"])
		}
	}
	backupPath := filepath.Join(stateDirectory(), "bridge-offloads-"+strings.Trim(bridge.GUID, "{}")+".json")
	if _, err := os.Stat(backupPath); errors.Is(err, os.ErrNotExist) {
		data, _ := json.Marshal(backup)
		if err := os.WriteFile(backupPath, data, 0o600); err != nil {
			return nil, err
		}
	}
	for _, row := range props {
		if slices.Contains(keywords, stringValue(row["RegistryKeyword"])) {
			if err := setAdvancedProperty(bridge, stringValue(row["RegistryKeyword"]), []string{"0"}); err != nil {
				return nil, err
			}
		}
	}
	if err := h.restart(bridge); err != nil {
		return nil, err
	}
	return []string{"已对网桥应用 DHCP 卸载兼容设置，物理网卡卸载保持原值；局域网是否提供 DHCP 仍需实际确认"}, nil
}

func stateDirectory() string {
	return filepath.Join(os.Getenv("ProgramData"), "Reims-Go", "NetworkBridge")
}
func nativeExecute(ctx context.Context, req Request) (Report, error) {
	var lock windows.Handle
	if req.Action != "inspect" {
		name, _ := windows.UTF16PtrFromString(`Global\ReimsGo.NativeBridge`)
		var err error
		lock, err = windows.CreateMutex(nil, false, name)
		if err != nil {
			return Report{}, err
		}
		defer windows.CloseHandle(lock)
		wait, err := windows.WaitForSingleObject(lock, 10000)
		if err != nil {
			return Report{}, err
		}
		if wait != windows.WAIT_OBJECT_0 && wait != windows.WAIT_ABANDONED {
			return Report{}, fmt.Errorf("其他网桥操作正在进行，稍后重试")
		}
		defer windows.ReleaseMutex(lock)
		if err := os.MkdirAll(stateDirectory(), 0o700); err != nil {
			return Report{}, err
		}
		sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;BU)")
		if err != nil {
			return Report{}, err
		}
		dacl, _, err := sd.DACL()
		if err != nil {
			return Report{}, err
		}
		if err := windows.SetNamedSecurityInfo(stateDirectory(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			return Report{}, err
		}
	}
	w, err := connectWMI()
	if err != nil {
		return Report{}, err
	}
	defer w.close()
	host := &nativeHost{ctx: ctx, w: w}
	database := &bridgeDatabase{Version: 2}
	statePath := filepath.Join(stateDirectory(), "state.json")
	raw, err := os.ReadFile(statePath)
	if err == nil {
		if json.Unmarshal(raw, database) != nil || database.Version != 2 {
			return Report{}, fmt.Errorf("网桥恢复记录无法读取，已停止修改")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Report{}, err
	}
	save := func() error {
		data, err := json.MarshalIndent(database, "", "  ")
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(stateDirectory(), "state-*.tmp")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if _, err := f.Write(data); err != nil {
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
		return os.Rename(f.Name(), statePath)
	}
	adapters, err := host.adapters()
	if err != nil {
		return Report{}, err
	}
	tap := findTap(adapters, req.TapName)
	currentGUID := tap.BridgeGUID
	current := findGroup(database, currentGUID, req.Owner)
	newManager := func(group *bridgeState, guid string) *bridgeManager {
		return &bridgeManager{host: &scopedNetwork{hostNetwork: host, guid: guid}, state: group, save: save}
	}
	newGroup := func() *bridgeState {
		group := &bridgeState{Version: 1, OperationOwner: req.Owner}
		database.Bridges = append(database.Bridges, group)
		return group
	}
	var notes []string
	if req.Action != "inspect" {
		if err := repairNetshRegistration(); err != nil {
			return Report{}, err
		}
		if current == nil && currentGUID != "" {
			current = newGroup()
		}
		switch req.Action {
		case "ensure":
			uplink := findAdapter(adapters, req.UplinkGUID)
			if !uplink.Physical || uplink.Status != "Up" {
				return Report{}, fmt.Errorf("选择一张已连接的物理出口网卡")
			}
			targetGUID := uplink.BridgeGUID
			if targetGUID == "" {
				for _, existing := range bridgeAdapters(adapters) {
					if currentGUID == "" || !sameGUID(existing.GUID, currentGUID) {
						return Report{}, fmt.Errorf("此 Windows 已有原生网桥，不能为其他出口另建独立桥；选择已有出口后重试")
					}
					for _, member := range adapters {
						if member.Bridged && !member.Physical && !member.Bridge && sameGUID(member.BridgeGUID, currentGUID) && member.Name != req.TapName {
							return Report{}, fmt.Errorf("其他设备仍使用当前网桥，先让其他虚拟机退出桥接，再切换出口")
						}
					}
				}
			}
			target := findGroup(database, targetGUID, "")
			if targetGUID != "" && sameGUID(targetGUID, currentGUID) {
				target = current
			}
			if target == nil && targetGUID == "" && current != nil && findAdapter(adapters, current.BridgeGUID).GUID == "" && current.Phase != "" {
				target = current
			}
			var moved *bridgeEntry
			if current != nil && current != target {
				for _, entry := range current.Entries {
					if entry.Owner == req.Owner {
						copy := entry
						moved = &copy
					}
				}
				manager := newManager(current, currentGUID)
				if currentGUID == "" {
					manager.host = &scopedNetwork{hostNetwork: host, guid: current.BridgeGUID}
				}
				moveReq := req
				moveReq.KeepTap = true
				if err := manager.release(moveReq); err != nil {
					return Report{}, err
				}
				notes = append(notes, manager.notes...)
			}
			if target == nil {
				target = newGroup()
			}
			if moved != nil {
				target.Entries = append(target.Entries, *moved)
			}
			target.OperationOwner = req.Owner
			manager := newManager(target, targetGUID)
			if err := manager.ensure(req); err != nil {
				return Report{}, err
			}
			notes = append(notes, manager.notes...)
			current = target
		case "release":
			if current != nil {
				manager := newManager(current, currentGUID)
				if currentGUID == "" {
					manager.host = &scopedNetwork{hostNetwork: host, guid: current.BridgeGUID}
				}
				if err := manager.release(req); err != nil {
					return Report{}, err
				}
				notes = append(notes, manager.notes...)
			}
		default:
			return Report{}, fmt.Errorf("不支持的网桥操作")
		}
		adapters, err = host.adapters()
		if err != nil {
			return Report{}, err
		}
		tap = findTap(adapters, req.TapName)
	}
	report := Report{Adapters: adapters, TapName: req.TapName, Notes: notes}
	bridge := findAdapter(adapters, tap.BridgeGUID)
	if bridge.GUID != "" {
		report.BridgeGUID = bridge.GUID
		report.BridgeName = bridge.Name
	}
	if current != nil {
		report.Managed = current.Owned
		report.RecoveryPending = current.Phase != ""
	}
	var uplinks []Adapter
	for _, adapter := range adapters {
		if adapter.Physical && adapter.Status == "Up" && sameGUID(adapter.BridgeGUID, bridge.GUID) && bridge.GUID != "" {
			uplinks = append(uplinks, adapter)
		}
	}
	if len(uplinks) == 1 {
		report.UplinkGUID = uplinks[0].GUID
	}
	if req.TapName != "" {
		switch {
		case tap.GUID == "":
			report.Problem = "tap_missing"
		case !tap.Bridged:
			report.Problem = "tap_unbound"
		case bridge.GUID == "" || len(uplinks) != 1:
			report.Problem = "uplink_unavailable"
		}
		if report.Problem == "" {
			tapLinked, uplinkLinked, err := bridgePortsLinked(bridge, tap, uplinks[0])
			if err != nil {
				return Report{}, err
			}
			if !tapLinked || !uplinkLinked {
				report.Problem = "bridge_internal_binding_failed"
				report.Notes = append(report.Notes, "网桥成员配置已存在，但 Windows 内部端口未接通；停机后检查并修复")
			}
		}
		report.Ready = report.Problem == "" && !report.RecoveryPending
	}
	if req.PID > 0 {
		processes, err := w.queryNamespace(`ROOT\CIMV2`, "Win32_Process", fmt.Sprintf("ProcessId=%d", req.PID), "Name", "CommandLine")
		if err != nil {
			return Report{}, err
		}
		report.LiveBackend = "unknown"
		if len(processes) == 1 && strings.HasPrefix(stringValue(processes[0]["Name"]), "qemu-system-") {
			line := stringValue(processes[0]["CommandLine"])
			args, err := windows.DecomposeCommandLine(line)
			if err == nil {
				for i, arg := range args {
					if arg == "-netdev" && i+1 < len(args) && (strings.Contains(args[i+1], "id=net0") || strings.Contains(args[i+1], "id=reimsbridge0")) {
						report.LiveBackend = strings.SplitN(args[i+1], ",", 2)[0]
						if report.LiveBackend == "tap" && !strings.Contains(args[i+1], "ifname="+req.TapName) {
							report.Problem = "live_tap_mismatch"
							report.Ready = false
						}
					}
				}
			}
		}
	}
	return report, nil
}

func repairNetshRegistration() error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\NetSh`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	value, _, err := key.GetStringValue("ebpfnetsh")
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	if value != "ebpfnetsh_prev.dll" {
		return nil
	}
	dir := filepath.Join(os.Getenv("SystemRoot"), "System32")
	if _, err := os.Stat(filepath.Join(dir, value)); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := verifySignature(filepath.Join(dir, "ebpfnetsh_preview.dll")); err != nil {
		return fmt.Errorf("Netsh 替代 helper 数字签名无效：%w", err)
	}
	backup := filepath.Join(stateDirectory(), "netsh-helper-before.json")
	if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		data, _ := json.Marshal(map[string]string{"name": "ebpfnetsh", "value": value})
		if err := os.WriteFile(backup, data, 0o600); err != nil {
			return err
		}
	}
	return key.SetStringValue("ebpfnetsh", "ebpfnetsh_preview.dll")
}
