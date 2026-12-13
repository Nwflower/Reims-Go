# 运行 ARM macOS 实验版

在启用 WHPX 的 Windows x86-64 主机上，可以通过 Stambha 运行 ARM macOS。ARM 功能处于预览阶段，需要单独导入 `stambha-hosted` 运行时，可与 Intel macOS 运行时共存。

使用 [ARM 预览发布页](https://github.com/Nwflower/Reims-Go/releases/tag/arm-preview-v0.2.16-arm.1) 的 preview.3 运行时即可从 IPSW 全新安装。无需另装该页的旧版客户端。旧版 ARM 运行时若缺少安装工具，仅支持从现有启动介质和系统盘创建。

## 准备与内存说明

- Windows x86-64 主机，启用 Windows 虚拟机监控程序平台（WHPX），并安装支持 Vulkan 的显卡驱动。
- 建议将数据目录放在 NVMe 或 SATA 固态硬盘上；放在机械硬盘上时制作安装介质更慢（机械硬盘实测 20 分 18 秒，NVMe 固态硬盘实测 9 至 13 分钟），系统恢复在机械硬盘上也不更快。
- 从 IPSW 安装时，数据目录需要至少 86 GiB 可用空间以存放虚拟安装盘与稀疏系统盘；若还需在客户端内下载约 25.6 GB 的 IPSW 镜像，下载前建议预留 112 GiB 以上空间。
- 手动使用既有介质创建时，需自行准备包含 `EFI/stela/stela.cfg` 的启动目录与分区标识匹配的独立可写虚拟磁盘（RAW 或 QCOW2），最低内存为 8 GiB。

Stambha 虚拟机的配置内存由固件、动态转译堆、代码缓存与 macOS 来宾系统共同划分。从 IPSW 全新安装最低要求 12 GiB 内存，推荐配置 16 GiB 或更高（配 8 个 vCPU）。配置 `16G` 内存时，恢复环境可见内存约为 8.9 GiB，已安装系统正常启动后 macOS 可见物理内存约为 9.6 GiB。

## 从 IPSW 全新安装

下载配套的 Reims-Go 客户端与支持 IPSW 安装的 `stambha-hosted` 运行时包（`reims-stambha-runtime-win-x64-stambha-arm64-preview.3.tar.zst`）并导入运行时后，无需单独制作安装介质，客户端可在一次启动流程内自动完成系统恢复与两次重启：

1. 在「本机」的「运行时」区域或通过 `runtime install` 导入 ARM64 运行时包（实测约 3 秒）。
2. 在新建虚拟机中选择「macOS ARM64（预览）」与「从 IPSW 全新安装」，选取本地的 macOS 27.2.1（26B131）IPSW 文件；或先点「下载 IPSW」从 Apple 下载（支持暂停和续传，保存到数据目录的 `images/arm64`，完成后核对 SHA-256），再点「使用」。创建阶段会连接 Apple 签名服务并生成虚拟安装盘与空白系统盘，在 NVMe 固态硬盘上实测约 9 至 13 分钟（预览版客户端实测 9 分 24 秒），在机械硬盘上实测约 20 分钟。
3. 启动虚拟机后，客户端首先以无窗口模式执行系统恢复写入（NVMe 实测约 21 至 34 分钟，预览版实测 21 分 13 秒；机械硬盘实测约 33 分 38 秒），期间不打开虚拟机图形窗口。恢复完成后进程自动退出，客户端卸下安装盘、切换至已安装的系统引导目录并自动执行第一次重启以配置 Metal 图形驱动目录（实测约 20 秒），随后自动执行第二次重启引导已安装的 macOS，约 1 至 4 分钟内打开 Reims vGPU 加速窗口并进入设置助理（NVMe 从点击启动到显示设置助理全程约 26 至 40 分钟，预览版实测约 26 分钟）。
4. 在打开的虚拟机窗口中完成 macOS 设置助理。首次登录进入桌面后，系统索引与缓存初始化会占用较高处理器和内存负载，约需 3 至 5 分钟趋于平稳；若桌面弹出键盘设置助理窗口，可直接退出。之后的日常使用中，从点击「启动」到出现登录窗口实测约 4 分钟，「关机」实测约 20 秒。

不要将虚拟机长时间无操作停留在设置助理界面。来宾系统的硬件看门狗在设置助理静置约 11 小时后会触发复位并使虚拟机退出；出现该复位后，原系统盘保持完整，再次点击启动即可继续完成设置助理。系统恢复一旦完成并切换为已安装系统，客户端不会再挂载安装盘重跑安装器。

建议把数据目录放在固态硬盘上；若只能使用机械硬盘，同一块慢速磁盘上同一时间只运行一台恢复安装并保持磁盘空闲。实测在同一块 5400 转机械硬盘上并行运行两台全新恢复时，宿主机服务间隙最长达 8 秒，其中一台虚拟机在进入安装器 248 秒后因来宾系统看门狗超时复位而退出（另一台实测出现最长 28.6 秒的宿主机服务间隙）。系统恢复在未收到拒绝错误而中途退出或被手动停止时不会自动重跑，用户再次启动该虚拟机会复用已生成的安装介质从头重新执行恢复，无需删除虚拟机重新制作介质。

## 网络

从 IPSW 创建的虚拟机默认使用 NAT。选择「桥接」并指定一张已连接的物理网卡后，恢复阶段仍使用 NAT，首次启动已安装的系统时才接入局域网。关机后可在虚拟机页面更换出口或切回 NAT。手动引导的镜像保持原有网络配置。

桥接需要启用 Npcap 网络桥接插件、安装 Npcap 并使用支持 `stream` 的 QEMU。网卡不可用时不会自动改用其他网络。命令行可在 `vm create` 或 `vm set` 中指定 `--driver builtin.driver.stambha --bridge-uplink "{网卡 GUID}"`，通过 `Get-NetAdapter -Physical` 查看网卡的 `InterfaceGuid`，使用 `--bridge-uplink=` 切回 NAT。

## 开发恢复模式与标准恢复

使用 IPSW 创建 ARM 虚拟机时默认开启开发恢复模式。开发恢复模式向 Apple 签名服务请求启动票据并跳过 Apple FDR 设备配置，安装完成后的 macOS 没有 FDR 设备配置数据与设备激活记录。

在新建界面关闭「开发恢复模式」开关或在命令行传入 `--development-restore=false` 时，安装器会尝试执行标准恢复流程。在实测环境中，标准恢复运行约 165 秒后在 `fdr_recover` 步骤中止，返回恢复错误 53（`AMRError: 53`）与 `INSTALL REFUSED`（日志同时记录代理信息复制失败，尚不能单独区分是虚拟设备被 Apple 恢复服务拒绝还是网络代理路径中断）。需要使用可用系统时，使用默认的开发恢复模式重新创建虚拟机。

## 命令行操作

在 PowerShell 中将示例文件名替换为实际路径，即可从零完成导入运行时、创建虚拟机与启动安装：

```powershell
.\reims-go.exe runtime install .\reims-stambha-runtime-win-x64-stambha-arm64-preview.3.tar.zst
.\reims-go.exe vm create --driver builtin.driver.stambha --restore-ipsw .\UniversalMac_27.2.1_26B131_Restore.ipsw --cpus 8 --memory 16G arm-macos
.\reims-go.exe vm start --driver builtin.driver.stambha --wait arm-macos
.\reims-go.exe vm stop --driver builtin.driver.stambha arm-macos
```

加上 `--wait` 时，命令会在前台打印恢复百分比与阶段提示，并在设置助理首帧窗口打开后返回退出码 `0`。不加 `--wait` 时，使用默认数据目录会交由桌面或托盘进程在后台跟进两次自动重启；通过 `--data-root` 指定独立数据目录时，命令会在后台拉起独立的 `vm watch-install` 进程自动续接重启，无需再次执行 `vm start`。

若已有现成的 Stambha 启动目录和虚拟磁盘，也可在新建界面切换到「现有启动介质与磁盘」模式，或继续使用 `--boot-volume` 与 `--disk`（或通过 `--usb-image` 指定预先包含兼容 Stambha EFI 的原始启动镜像）手动创建：

```powershell
.\reims-go.exe vm create --driver builtin.driver.stambha --boot-volume .\arm-boot --disk .\arm-system.qcow2 --cpus 8 --memory 16G arm-manual
```

客户端的「关机」会请求 macOS 正常退出。在桌面上，macOS 可以提示保存工作。在登录窗口，客户端通过 Windows OCR 识别电源菜单中的「关机」，目前支持英语、简体中文和繁体中文菜单。若提示无法识别，请在虚拟机中手动选择「关机」。只在来宾无响应时使用强制停止。
