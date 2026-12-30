# Windows 宿主机 Wi-Fi 虚拟化可行性

首个验证组合选 Windows x64、Intel macOS 26.7.2（25G332）和 `runtime-1ca308b` 主运行时。复用已有 `reims-wlan`、Windows Native Wi-Fi 后端和 `ReimsWlan` 客体驱动，先用现有 NAT 验证从宿主关联状态到客户机无线发包的完整链路。Reims-Go 的桥接和 Stambha ARM64 分别验收。

Windows 上的 Intel 虚拟机可以在「配置 → 网络与连接」中启用「虚拟 Wi-Fi（预览）」。先关闭虚拟机并应用 NAT 模式，再使用支持 Native Wi-Fi 的主运行时开启。冷启动后在兼容的 macOS 构建中打开「系统设置 → Wi-Fi」查看扫描结果；Windows 11 可能提示为 QEMU 允许定位访问。该预览可能随上游首次启动流程更新 OpenCore 镜像，客体加入网络也可能改变宿主关联。自定义 OpenCore 请先单独备份。

桥接版本保留原来的 Npcap AF_UNIX 通道，以 `reims-wlan` 替换该通道上的一张客体虚拟网卡。Windows 无线后端按 Npcap 所选 WLAN 的 GUID 获取关联状态和扫描结果。macOS 关闭 Wi-Fi 时断开自己的网络，Windows 保持原连接；需要切换热点时在 Windows 操作。桥接模式要求启动时 WLAN 已连接。若要换物理网卡或网络模式，先关机并关闭虚拟 Wi-Fi。

桥接开关只对声明 `windows-wifi-bridge-v1`、包含新 `reims-ctl` 和重新链接 Native Wi-Fi 后端的 Windows 运行时开放。已经发布的 `c3f4008`、`1ca308b` 均缺少这套能力。打包时须验证控制程序与 QEMU 同属本次构建，再写入能力声明。部署前通过 macOS 开关、真实扫描、Windows 切换两处热点、DHCP/ARP/NDP 和本机 LAN 往返测试。回退运行时前先关闭虚拟 Wi-Fi。

如果目标是在 Mac 上控制 iPhone，Apple 的「iPhone 镜像」要求 Apple 芯片或 T2 芯片，并同时使用 Wi-Fi 和蓝牙。Windows 的现有虚拟无线后端只提供 Wi-Fi，上游也记录了 Intel 虚拟机可以打开镜像应用但无法连接的报告。扫描、桥接和 AirPlay 接收不能作为 iPhone 镜像通过的证据。 [Apple iPhone 镜像要求](https://support.apple.com/120421) · [reims-vgpu 已知问题](https://github.com/qmdq/reims-vgpu/blob/8ab97b7d59a5bafa46c6f98739cb3ed37c189f0a/docs/known-issues.md#apples-iphone-mirroring-doesnt-work-in-a-vm)

### Windows 蓝牙兼容性复测

在 Windows 上导入支持 `windows-bluetooth-le-scan-v1` 的运行时后，关闭 Intel macOS 虚拟机，在「网络与连接」先打开「虚拟 Wi-Fi」，再打开「虚拟蓝牙」。下次冷启动会挂载蓝牙控制器。回滚时先关闭虚拟蓝牙，再按需关闭虚拟 Wi-Fi。

#### Windows API 扫描与配对预览

启用蓝牙的 Windows 主机可使用新版 `reims-ctl bluetooth scan` 查找 Classic 和 BLE 设备。Windows 也可能返回已配对但当前不在附近的设备。使用 `reims-ctl bluetooth pair -- "<扫描返回的 id>"` 让 Windows 发起配对，并在 Windows 上处理系统提示。

要从 macOS 客户机发起这些操作，先在 Windows 的目标虚拟机目录内将现有 `.reims-go-tools.json` 的 `host_bluetooth_enabled` 设为 `true`，再重启 Reims-Go 使配置生效。仅为你信任的虚拟机打开此权限。客户机需要已连接的 Guest Tools，宿主需使用包含 `reims-ctl bluetooth` 的运行时。

在客户机终端读取 Guest Tools 的连接配置，然后扫描和选用目标设备的 `id`。

```sh
. "$HOME/Library/Application Support/ReimsGuestTools/config"
curl -fsS --max-time 50 -H "Authorization: Bearer $REIMS_TOKEN" \
  "$REIMS_HOST_URL/v1/host-bluetooth"
curl -fsS --max-time 95 -H "Authorization: Bearer $REIMS_TOKEN" \
  -H 'Content-Type: application/json' --data '{"id":"<扫描返回的 id>"}' \
  "$REIMS_HOST_URL/v1/host-bluetooth"
```

成功配对后结果为 `paired`，已有配对返回 `already_paired`。配对由 Windows 保存。把 `host_bluetooth_enabled` 改回 `false` 并重启 Reims-Go 即可撤销客户机调用权限。该预览通过 Guest Tools 提供扫描和配对，macOS 系统蓝牙、GATT 数据转发及 iPhone 镜像尚待单独验证。

本机 Intel `8087:0037` 使用原厂 `BTHUSB` 时，12 秒扫描窗口返回 68 个端点，其中 Classic 17 个、LE 51 个，53 个尚未配对。从 Windows 请求隔离虚拟机的 Guest Tools 接口，扫描返回 71 个端点，耗时约 13 秒。隔离的 Tahoe 26.7.3 经 Guest Tools 收到 75 个端点，已配对设备的调用返回 `already_paired`。同一会话中客体虚拟 Wi-Fi 保持开启，桥接 HTTPS 请求成功。新增物理配对待验证。

蓝牙权限测试、架构检查和原生 Windows 桥接测试均通过。Guest Tools 全量测试未通过，文件夹挂载用例失败，安装脚本用例超时。

#### USB 直通可行性

- 本机的 Intel 无线蓝牙控制器（`8087:0037`）由 Windows 的 `BTHUSB` 驱动管理。测试运行时的 `reims-ctl usb` 能识别该控制器，状态为无法打开。系统未安装 UsbDk。
- Intel 原驱动 `oem132.inf` 已导出，目录签名校验通过。Windows 设备安装 API 拒绝为该控制器选择通用 WinUSB，设备随后仍由 `BTHUSB` 驱动且状态为已启动。隔离副本的验收需要先让 QEMU 能直接打开该控制器，再核对同一启动命令中的 `usb-host` 和 `reims-wlan`。
- OpenIntelWireless 的 IntelBluetoothFirmware 驱动匹配表未列出 `8087:0037`。即使 QEMU 成功直通，Tahoe 对这个型号的驱动加载、开启、扫描和配对仍需分别验证。 [IntelBluetoothFirmware 设备匹配表](https://github.com/OpenIntelWireless/IntelBluetoothFirmware/blob/master/IntelBluetoothFirmware/Info.plist)
- QEMU 已编入 `usb-reims-bt` 和 `usb-host`。前者的真实蓝牙共享服务依赖 Linux HCI 用户通道。后者在 Windows 上依赖 UsbDk 或适配器对应的 WinUSB、libusbK、libusb0 驱动。普通 USB 蓝牙另需验证 Tahoe 驱动绑定、BLE 扫描和设备配对。 [reims-vgpu 蓝牙文档](https://github.com/qmdq/reims-vgpu/blob/8ab97b7d59a5bafa46c6f98739cb3ed37c189f0a/docs/wireless.md#bluetooth) · [Windows USB 蓝牙驱动](https://learn.microsoft.com/windows-hardware/drivers/usbcon/supported-usb-classes)
- 当前 Q35 Intel 客体没有 T2。上述 USB 或 HCI 路径只涵盖蓝牙，Apple 的 iPhone 镜像仍需满足独立的 Mac 硬件条件。 [Apple iPhone 镜像要求](https://support.apple.com/120421)

## 源码与运行时基线

| 层 | 基线与归属 |
| --- | --- |
| Reims-Go | `2bc3b2da7cd07a9e2d3b025af9b89fb8ad6940c3`。负责启动、配置、宿主能力报告、Npcap 数据面、界面和诊断。 |
| reims-vgpu | `8ab97b7d59a5bafa46c6f98739cb3ed37c189f0a`。负责 Windows 无线控制、客体 kext、`reims-ctl` 与驱动交付。 |
| QEMU 源码 | 上述 reims-vgpu 的 `vendor/qemu` 指向 QEMU 11.2.0 分支上的 `910ed33bc42d0978bfccfac99604018269b357fa`。在 [固定提交的设备源码](https://github.com/steelbrain/qemu-reims-vgpu/blob/910ed33bc42d0978bfccfac99604018269b357fa/hw/net/reims-wlan.c) 核对了寄存器、DMA、MSI-X 和 netdev 实现。 |
| Windows 实测候选包 | [`runtime-1ca308b` Alpha](https://github.com/reims-go/reims-vgpu/releases/tag/runtime-1ca308b) 的主组件搭载 QEMU 11.2.0，包内 QEMU 提交为 `84f5c1b5e5e2203e3def691914730fc2f58d763e`。候选包与源码基线使用不同 fork 的提交。 |
| Windows ARM64 客户机 | 当前 Reims-Go 通过 `stambha-engine.exe boot-plan` 启动单独打包的 `stambha-hosted` 运行时。已安装的预览包为 `stambha-arm64-preview.3`，其启动器选择的是包内 `qemu-system-x86_64.exe`。 |

## 控制面与数据面

- **无线控制面。** reims-vgpu 的 `crates/reims-vgpu-wireless/src/station/native_wifi/` 用 `WlanEnumInterfaces` 枚举，使用 `WlanQueryInterface` 查询关联、RSSI 和信道，用 `WlanScan` 和 BSS 列表读扫描结果，注册 ACM 通知并通过跟随状态机处理断开、重连和适配器变化。当前自动优先已连接的适配器，并在可用时保留所选适配器。用户指定 GUID 和区分硬件、软件射频关闭的显式接口仍待接入。可用 `wlan_intf_opcode_radio_state` 获取各 PHY 状态。
- **权限与宿主控制。** 让 QEMU 持有 Native Wi-Fi 会话，管理器从运行时获取结构化状态，避免 UI 高频读取受限数据或为两个进程分别触发授权。拒绝访问时分别报告授权不足、无网卡、射频关闭和未关联，未知频段或信号值保持未知。当前上游允许客体在部分条件下让 Windows 加入或离开网络。首版产品建议先实现跟随宿主模式，客体操作只影响本虚拟接口。诊断不记录凭据，分享日志时脱敏 SSID/BSSID。 [Microsoft Wi-Fi 访问与定位权限](https://learn.microsoft.com/windows/win32/nativewifi/wi-fi-access-location-changes) · [射频状态](https://learn.microsoft.com/windows/win32/api/wlanapi/ns-wlanapi-wlan_radio_state)
- **PCI 设备。** `reims-wlan`（`1234:5248`）已经有 BAR0、设备状态、版本、门铃和 MSI-X，使用 guest RAM 中的四条 DMA ring 承载控制请求、异步事件、TX 与 RX。以太网帧经 QEMU netdev 收发，Rust 后端只处理无线控制。设备现为不可迁移，`reims-ctl` 会拒绝相关挂起操作。客户端需要按实际设备启用状态约束挂起与含内存快照。
- **NAT。** Intel 路径由 `reims-ctl` 生成 QEMU 参数。无线开启时，`virtio-net-pci` 和 `reims-wlan` 通过 QEMU hub 共享一个 `-netdev user`。客体驱动确认无线链路后，有线链路才降下；失去无线时启用有线回退，普通断开有约 5 秒延迟。上游复用原有 DHCP 身份及端口转发。NAT 出站实际由 Windows 路由选择；能看到 Wi-Fi SSID 不保证流量走该网卡。首轮在隔离测试网络确认 Wi-Fi 是实际出口，LAN 入站需要单独核对转发规则，LAN mDNS 和原生组播按桥接或独立代理验收。 [QEMU 网络后端](https://www.qemu.org/docs/master/system/devices/net.html)
- **Npcap 桥接。** [Reims-Go 网络参数](../internal/macos/reims/network.go) 关闭内置网络后写入 `stream`（AF_UNIX）和一张客体网卡。关闭虚拟 Wi-Fi 时使用 `virtio-net-pci`，开启后由配套启动器换成 `reims-wlan`。[packetbridge](../internal/packetbridge/bridge.go) 在该客体的专用连接上学习私有 MAC，并复用现有 [MAC 转换](../internal/packetbridge/frame.go) 处理 ARP、DHCP 和 NDP。Npcap managed mode 提供 Ethernet 帧，数据收发依赖 Windows WLAN 的正常关联。 [Npcap 开发指南](https://npcap.com/guide/npcap-devguide.html)

## macOS 客体兼容性

CoreWLAN 的 `CWWiFiClient` 和 `CWInterface` 用于应用查询和操作系统已注册的无线接口。公开的 NetworkingDriverKit 网络驱动机制仅支持 Ethernet，无法用通用 Ethernet dext 得到原生 Wi-Fi 枚举。现有 `guest/wlan` 通过 IOKit 匹配 PCI 设备，使用 Graft 适配系统的私有 IO80211 ABI，较新的系统涉及 Skywalk，较旧系统走对应接口变体。驱动需要按架构与内核构建号匹配；`RwlnBuild.hpp` 是当前兼容门禁。 [Apple CoreWLAN](https://developer.apple.com/documentation/corewlan) · [Apple NetworkingDriverKit 示例](https://developer.apple.com/documentation/pcidriverkit/connecting-a-network-driver)

| 客体 | 驱动部署与证据 |
| --- | --- |
| Windows 上的 Intel macOS | `reims-ctl` 在首次开启无线后更新 OpenCore 镜像，上游记录会保留原镜像。自定义 OpenCore 不宜自动替换，需保留其配置并安排单独部署。上游报告 Windows 11、Broadcom、macOS 26.7.2 上完成真实 WPA2 加入、双向传输和再次加入；15.8.2 的 Windows 证据为模拟网络。其余构建以源码名单和独立实测为准。 |
| Windows 上的 ARM64 macOS | 上游 arm64e kext 通过 Ambrosia 的配置包加入内核集合，列出的目标构建为 14.6.1、15.6.1、26.6.2。上游仍拒绝 Windows 上对 ARM 客体执行 `--wireless`。Reims-Go 的 Stambha 启动链与 Ambrosia 不同，需先验证设备能否看到内层 ARM guest，以及 DMA、中断、arm64e kext 和内核集合的部署路径。 |
| macOS 27 | 当前源码没有该版本的受支持 Wi-Fi 驱动构建。继续使用对应平台的 Ethernet 网络，单独立项验证 ABI 适配。 |

上游实测与支持矩阵见 [reims-vgpu 固定版本的无线文档](https://github.com/qmdq/reims-vgpu/blob/8ab97b7d59a5bafa46c6f98739cb3ed37c189f0a/docs/wireless.md)。

## 初始验证

| 检查 | 结果 |
| --- | --- |
| Windows Native Wi-Fi | 在沙箱外的当前用户环境调用 `WlanOpenHandle` 和 `WlanEnumInterfaces` 均返回 0，协商 API 版本 2，枚举到 1 张已连接的无线网卡。`WlanQueryInterface(radio_state)` 返回 0，7 条 PHY 记录的软件与硬件射频开关均为开启。受限执行环境中 `WlanOpenHandle` 返回 5，不能据此判断定位权限状态。探测未读取 SSID/BSSID 或改变连接。 |
| 已安装运行时 | `c3f4008` 主组件、其 Wire 2 组件以及 `stambha-arm64-preview.3` 的设备帮助均找不到 `reims-wlan`。 |
| 预发布候选包 | 核对发布的 SHA-256 后，在独立数据目录解包。`1ca308b` 主组件的 `-device reims-wlan,help` 显示 `radio=native-wifi` 支持，`reims-ctl create/set --help` 均列出 `--wireless`。该包的 `compat/wire2` 组件依然缺少此设备。 |
| QEMU 冷态冒烟 | 在主组件上以暂停的 Q35/TCG、无磁盘和空测试 radio 启动，QMP `query-pci` 同时返回有线卡和 `1234:5248` 无线卡；两张卡挂在同一个 NAT hub，`running=false` 符合客体驱动未启动的预期。QEMU 正常退出。该测试覆盖设备实例化，不覆盖真实无线关联或数据收发。 |
| 预览配置冒烟 | 在隔离配置与空磁盘上运行 `1ca308b` 的 `set --wireless true` 和 `command`，验证选项保存且生成 `radio=native-wifi` 与同一 NAT hub；保存 `--wireless false` 后，启动命令恢复单有线网卡。原虚拟机未参与启动。 |
| 驱动构建号解析 | 单独运行 `crates/reims-ctl/src/wlan_builds.rs` 的 2 项现有 Rust 测试，全部通过。 |
| 仓库检查 | `node scripts/debug/check.mjs` 通过。完整 lint 受 Go 1.27.5 下载中断和前端依赖未安装阻塞。QEMU 子模块 Git 下载中断，通过固定提交的单个 C 源文件完成检查；本轮未从源码构建 QEMU 或运行 qtest。 |
| 客体与性能 | 在本机待验证。现有 Intel VM 的最近一次退出为非正常关机，尚未建立已知兼容、可丢弃的客体测试基线。未测 CoreWLAN 枚举、真实 DHCP、IPv4/IPv6/DNS、LAN 或互联网流量、mDNS/组播、宿主切网恢复、24 小时稳定性及性能。 |

## 桥接阶段验证

| 检查 | 结果 |
| --- | --- |
| 宿主真实扫描 | Windows 的 `WlanScan` 返回成功，ACM 通知报告扫描完成，`WlanGetNetworkBssList` 返回 17 条接入点记录。探测只统计数量，未记录 SSID、BSSID 或网卡标识。 |
| 无线控制协议 | 将新编译的 Native Wi-Fi 后端绑定到配置所选的 Windows 无线网卡，用测试程序发送客体无线请求。开机命令报告已关联，扫描命令返回 16 条接入点记录，关闭后收到链路断开，再次开启回到同一接入点。测试未启动 macOS。 |
| 启动计划 | 在独立配置里运行新构建的 `reims-ctl`。开启虚拟 Wi-Fi 后只生成接入桥接 stream 的 `reims-wlan`，关闭后恢复同一 stream 上的 `virtio-net-pci`。 |
| 桥接与无线单元测试 | Reims-Go 的桥接、启动、配置及架构相关测试通过，覆盖客体私有 MAC 切换和 ARP 双向转换。Windows 上通过 `reims-ctl` 的 87 项 QEMU 测试及独立工作区中无线和 AWDL 库的 148 项测试。 |
| 本机 Npcap 数据面 | 所选 WLAN 的 Npcap 1.90 捕获句柄可激活，链路类型为 Ethernet。仓库的 Windows 宿主 UDP 接收测试在桥接改动前后都超时。单独复测时，Npcap 的 SendToRx 注入返回 Windows 错误 1233。Windows 宿主接收需要继续验收。 |
| 设备实例化 | 在已有 Alpha QEMU 上以无磁盘的暂停虚拟机验证 PCI 设备及 stream netdev。该实验使用 TCP loopback 和空 radio，AF_UNIX 对端认证由 Reims-Go 的独立测试覆盖。 |
| 新运行时 | 从源码构建 Windows QEMU 11.2.0、`reims-ctl` 和 `reims-util`，在独立数据目录打包并通过 Reims-Go 导入校验。新 QEMU 装载虚拟无线设备且能识别所选 WLAN，配置已存在的桥接链路后完成设备自检。 |
| macOS Tahoe 26.7.3 | 从写时复制磁盘启动，OpenCore 副本更新后无线驱动报告启动成功。登录后的 Wi-Fi 菜单显示当前关联和 15 条其他网络。通过 macOS 的 `networksetup` 关闭再开启 `en0`，查询结果依次为 Off 和 On。 |
| 客体 IPv4 桥接 | `en0` 获得 IPv4 和 DHCP 默认网关，默认路由经 `en0`，客体能 ping 通局域网网关。登录后在客体解析 `www.baidu.com` 并直连完成 IPv4 HTTPS。`example.com` 的 HTTPS 连接被重置，`www.microsoft.com` 超时。后两站在 Windows 上以同样的直连方式访问成功。 |

本机测试包为 `281926d-wifi-bridge`，需配合含桥接虚拟 Wi-Fi 开关的 Reims-Go 客户端。导入测试运行时前确认目标 VM 已关机。启用时在「配置 → 网络与连接」保留桥接模式，选已连接的 Windows WLAN，再启用「虚拟 Wi-Fi（预览）」。从该运行时切回旧版时，先在客户机内正常关机，再关闭 Reims-Go 的虚拟 Wi-Fi 并切回旧运行时。已保存的 OpenCore 原镜像可用于恢复。

## 分阶段落地

1. **Intel NAT 验证与最小接入。** 用独立数据目录、已知兼容构建的测试 VM 和磁盘副本或 overlay 冷启动。用 `reims-ctl set <VM> --wireless` 验证当前配套驱动与真实流量，跟随宿主场景由测试人员切换 AP。随后在 Reims-Go 共享宿主/驱动能力中探测实际选中 QEMU 的设备与 radio、控制程序参数、客体构建、OpenCore 交付以及网络模式。最小 UI 提供按 VM 默认关闭的开关，显示权限、驱动诊断和试验范围。能力不足时保持原网络路径并说明原因。仅运行时跟随宿主规则需要补足时，才扩展 Native Wi-Fi 控制层。
2. **状态与网卡选择。** 运行时使用稳定的 WLAN GUID 选择适配器，提供连接状态、SSID、可用时的 BSSID、实测信号和信道/频段，并报告权限与数据出口。NAT 的无线出口需独立验证；多出口时通过有效路由诊断或后续明确绑定实现。扫描由显式操作触发或通过已有控制面限频，适配器消失时显式报告。
3. **Npcap 桥接。** 以同一 stream 验证虚拟 Wi-Fi 开关、私有 MAC 和宿主热点切换，再验证 DHCP 续租、IPv6 NDP、双向 LAN TCP/UDP、IPv4/IPv6 组播和 mDNS。测试禁止二级 MAC 或启用客户端隔离的 AP。
4. **Stambha ARM64。** 从 macOS 26.6.2 开始单独验证内层 PCI、DMA/MSI-X 与版本匹配的 arm64e kext。先完成识别、关联状态和 NAT 收发，再评估桥接。USB 蓝牙直通、HCI、BLE、AWDL、AirDrop 和 iPhone 镜像另行验收。

## 验收和回滚

- 对同一宿主、AP、虚拟机磁盘与系统构建，先记录现有 NAT、桥接基准，再逐一对比 Wi-Fi 路径。记录宿主 Windows 版本、无线驱动、AP、QEMU 与客体构建号。用 `networksetup -listallhardwareports`、`ioreg`、`CWWiFiClient.interfaces()` 和系统设置核对原生无线枚举。通过路由、接口计数或抓包确认测试流量进出客体 Wi-Fi，排除有线回退掩盖结果。
- 测 IPv4 DHCP、IPv6 RA/SLAAC（按后端能力加 DHCPv6）、DNS、互联网 HTTPS、LAN TCP/UDP 双向收发。由两个 LAN 端验证桥接 mDNS 和组播，记录任一方向的缺失。断开、重连和切换 AP 时记录宿主关联、客体链路、重新取址到业务恢复的时间，分别报中位数和 p95。拒绝定位、临时撤销权限和关闭射频各执行一次，检查诊断与有线回退。
- 用相同端点和负载记录吞吐、往返时延、丢包和 QEMU CPU。24 小时运行覆盖空闲与有流量时段，定时记录 QEMU 与桥接进程私有内存、句柄、线程和掉包，观察是否持续增长，并保存崩溃及断线记录。以上数据属于发布验收，本轮报告无性能数值。
- 测试包只在隔离环境冷启动。已挂起的 VM 应先用原运行时恢复并关机，再切换包。回滚时关机、关闭无线配置、按需要恢复之前保留的 OpenCore 镜像，重新选择原运行时和原网络模式，再确认只有原来的 NAT 或桥接路径。原有运行时、镜像和快照应留到验证完成。
