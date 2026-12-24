# 更新日志 / Changelog

此处记录 Reims-Go 客户端的变更，最新版本在前。便携运行时 `runtime-*` 的更新说明见 [GitHub Releases](https://github.com/Nwflower/Reims-Go/releases)。

Client releases are listed newest first. Release notes for portable runtimes (`runtime-*`) are available on [GitHub Releases](https://github.com/Nwflower/Reims-Go/releases).

## v0.3.1 — 2026-12-22

[中文](#cn-v0.3.1) | [English](#en-v0.3.1)

<h3 id="cn-v0.3.1">新增功能</h3>

- Windows 上从 IPSW 安装的 ARM64 macOS 虚拟机可通过 Npcap 桥接到指定网卡。恢复期间仍使用 NAT，关机后可更换网卡或切回 NAT。 — [@kongweiguang](https://github.com/kongweiguang)
- 支持通过命令行参数 `--headless` 以无头模式启动或恢复虚拟机（`vm start --headless`、`vm resume --headless` 与 `vm create --start --headless`），并在桌面端与托盘中识别无头运行状态。 — [@Nwflower](https://github.com/Nwflower)
- Windows 使用兼容运行时时，x86 macOS 创建向导可选择并确认一块可写的离线物理整盘，用于手动安装。创建和每次启动前都会核对目标身份。裸设备系统盘不支持自动安装或挂起。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 虚拟机设置可添加 NAT 网卡、新建或挂载 NVMe 虚拟数据盘，并在兼容运行时下重定向 USB 设备。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- `reims-go vm import <目录>` 把已有的 reims-ctl 虚拟机目录注册进当前数据根，列表和窗口中可直接启动，无需重新创建或移动文件 — [@MisonL](https://github.com/MisonL)

### 体验优化

- Apple 芯片 Mac 的宿主体检、命令行和诊断统一显示虚拟化状态，补齐 Nivfold 后可刷新恢复。支持修改已关机虚拟机的配置、使用钥匙串保护插件机密和手动查看更新，修复了迁移扩展属性时的权限错误。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复 Windows 上多个任务同时预取 OpenCore、OcBinaryData 或 OVMF 时，写入缓存偶尔提示“拒绝访问”的问题。 — [@reiasu2](https://github.com/reiasu2)
- 修复受管虚拟机根进程退出且 PID 被新进程复用时，旧进程退出清理会误删新进程记录并导致按 PID 停止或状态查询失效的问题。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 修复 Windows Hypervisor 启动项切换为关闭并重启后按钮无法切回开启的问题，设置页现在分别显示启动项与当前运行状态。 — [@xiaoshuai0317](https://github.com/xiaoshuai0317)
- Windows 桥接网络使用 Npcap 批量发送已缓冲的出站帧，减少连续传输时的逐帧调用开销。缺少队列接口时仍逐帧发送。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 修复新版运行时创建或更新 macOS 虚拟机时跳过 OpenCore 与 OVMF 预取的问题，统一通过宿主网络配置（系统根证书、系统代理与 GitHub 镜像加速）预取并校验固定启动资源，避免因本地 HTTPS 代理证书触发 UnknownIssuer 失败。 — [@yxc0915](https://github.com/yxc0915)
- 通过 QMP 控制 macOS 时，多格滚轮输入会逐格发送，避免一次滚动只移动几个像素。取消操作会停止后续输入。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 标题栏右侧的空白区域现在可以拖动窗口，此前只有左半部分能拖动；搜索、主题与窗口按钮保持原有点击行为。 — [@luluandpipi](https://github.com/luluandpipi)
- 修复在缺乏 WHPX 嵌套虚拟化属性（hr=0x80370302）的 Windows 11 宿主机上搭配具备 nested-virt-nonfatal 能力的运行时时，非致命 QEMU 警告被误判为致命错误导致自动装机看门狗误停以及启动失败重试误写入 kernel-irqchip=off 的问题；同时统一 CLI 启动准备与宿主机优化评估改用运行时 capabilities 判定，与 GUI 启动路径保持一致。 — [@yxc0915](https://github.com/yxc0915)
- 在 Windows on ARM 上运行 x64 客户端时，体检页和 doctor 会说明宿主架构限制，不再建议启用 WHPX 或重启。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 修复 Windows 剪贴板文本超过大小上限时被静默截断并缓存同步的问题，现在统一按超限拒绝并与图片和文件剪贴板保持一致。 — [@NeXTELCAS](https://github.com/NeXTELCAS)
- 修复 Windows 上选择文件或取消选择时，客户端可能意外退出或键盘无法继续操作的问题。 — [@yfl520](https://github.com/yfl520)
- 修复 Windows 上带中文名称的恢复点显示乱码及无法删除的问题。 — [@Forensax](https://github.com/Forensax)
- 在运行中挂载或弹出 Guest Tools 工具盘后，挂起前会核对实际工具盘和启动配置，避免保存无法恢复的会话。恢复时若磁盘不符，会列出缺少和新增的文件。 — [@reiasu2](https://github.com/reiasu2)
- Intel macOS 离线安装会先检查安装介质和系统盘。无法确认磁盘为空、容量不符或分区信息不完整时，停止自动格式化。 — [@reiasu2](https://github.com/reiasu2)
- 修复插件面板、视图和镜像源因入口目录重复或缺失而无法安装或打开的问题。 — [@reiasu2](https://github.com/reiasu2)
- 恢复挂起快照时会核对虚拟机进程和磁盘，避免误操作同名实例。新版运行时无需改写配置，旧版恢复中断后也能还原原配置。 — [@reiasu2](https://github.com/reiasu2)
- 启动 macOS 自动装机前校验官方离线安装镜像，避免使用本地 DMG 或在线恢复介质时误入 REIMSHELP 缺失报错循环。 — [@yxc0915](https://github.com/yxc0915)

<h3 id="en-v0.3.1">New Features</h3>

- Windows ARM64 macOS VMs installed from an IPSW can bridge to a selected adapter via Npcap. Restore still uses NAT. Shut down the VM to change adapters or switch back to NAT. — [@kongweiguang](https://github.com/kongweiguang)
- Add explicit CLI headless mode (`vm start --headless`, `vm resume --headless`, and `vm create --start --headless`) without opening a VM display window, with runtime capability probing and headless state handling in the desktop app and tray. — [@Nwflower](https://github.com/Nwflower)
- On Windows with a compatible runtime, the x86 macOS wizard can target a confirmed, writable offline physical disk for manual installation. The target identity is checked before creation and every launch. Automatic installation and suspend are unavailable for raw system disks. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- VM settings can add NAT adapters, create or attach virtual NVMe data disks, and redirect USB devices with a compatible runtime. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- `reims-go vm import <directory>` registers an existing reims-ctl VM folder in this data root so it can be listed and started without recreating or moving files — [@MisonL](https://github.com/MisonL)

### Improvements

- Apple silicon Macs now show consistent virtualization status in the app, CLI and diagnostics. Refresh after installing Nivfold, edit stopped VM settings, protect plugin secrets with Keychain and check for updates manually. Data migration now handles system-managed file attributes. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Fix intermittent “Access is denied” errors on Windows when multiple tasks cache the same OpenCore, OcBinaryData or OVMF download. — [@reiasu2](https://github.com/reiasu2)
- Preserve a newly registered managed VM process when an exiting process's PID has been reused, preventing stale cleanup from removing the active PID entry and breaking PID-based stop or running checks. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- Fix the Windows Hypervisor switch being stuck on disable after turning the boot entry off and rebooting, and show the boot entry and running state separately in settings. — [@xiaoshuai0317](https://github.com/xiaoshuai0317)
- Windows bridged networking batches buffered outbound frames with Npcap to reduce per-packet calls during sustained transfers. Older libraries retain single-packet sends. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- Fix skipped boot-asset prefetch on newer runtimes when creating or updating macOS VMs, prefetching OpenCore, OcBinaryData, and OVMF through the host network stack (system root certificates, OS proxy, and GitHub mirror) to avoid UnknownIssuer TLS failures. — [@yxc0915](https://github.com/yxc0915)
- Multi-step QMP scrolling now spaces wheel events so macOS can apply scroll acceleration. Canceling stops the remaining steps. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- The empty area on the right side of the title bar now drags the window instead of only the left half. The search, theme and window buttons keep their existing click behavior. — [@luluandpipi](https://github.com/luluandpipi)
- Fix false qemu_fatal_error auto-install pauses and unintended kernel-irqchip=off fallback writes when nested-virt-nonfatal runtimes emit the non-fatal WHPX nested-virtualization advisory (hr=0x80370302) on Windows 11 hosts, and align CLI start preparation and host optimization checks to read runtime capabilities consistently with GUI launches. — [@yxc0915](https://github.com/yxc0915)
- The x64 client now identifies Windows on ARM in host checks and doctor without prompting users to enable WHPX or reboot. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- Reject oversized Windows clipboard text instead of silently truncating and caching partial content, matching the size limit behavior used for images and files. — [@NeXTELCAS](https://github.com/NeXTELCAS)
- Fix a possible crash or loss of keyboard focus after selecting a file or cancelling the file picker on Windows. — [@yfl520](https://github.com/yfl520)
- Display existing localized restore-point names correctly and allow them to be deleted on Windows. — [@Forensax](https://github.com/Forensax)
- Suspend now checks the live Guest Tools disk against the startup configuration to avoid saving a session that cannot be resumed after a pending disk change. Resume lists missing and unexpected files when the attached disks differ. — [@reiasu2](https://github.com/reiasu2)
- Offline installation of Intel macOS now checks the installer and system disk before formatting. It stops automatic formatting if the disk cannot be verified as blank, its size differs, or partition information is incomplete. — [@reiasu2](https://github.com/reiasu2)
- Fix installation and loading of plugin panels, views and image sources when the host duplicated or omitted the panel directory. — [@reiasu2](https://github.com/reiasu2)
- Resume verifies the VM process and open disks before loading a snapshot. New runtimes leave the configuration untouched. Older runtimes can recover the original configuration after an interrupted resume. — [@reiasu2](https://github.com/reiasu2)
- Enforce offline installer media checks before starting macOS auto-install, preventing local DMG or online recovery VMs from entering the REIMSHELP missing-helper loop. — [@yxc0915](https://github.com/yxc0915)

## v0.3.0 — 2026-12-11

[中文](#cn-v0.3.0) | [English](#en-v0.3.0)

<h3 id="cn-v0.3.0">新增功能</h3>

- 支持在桌面界面与命令行中从 Apple IPSW 创建 ARM macOS 虚拟机，并在启动后自动完成无窗口系统恢复与两次重启直至打开设置助理窗口。 — [@yxc0915](https://github.com/yxc0915)
- 所有虚拟机关机后，可在设置中一键迁移数据目录。切换到新目录后自动清理已迁移的数据。 — [@ELDment](https://github.com/ELDment)
- 在应用设置中新增默认关闭的「GitHub 中国镜像加速」选项，支持多组国内镜像预设、自定义 HTTPS 代理链接与一键连通性测试。 — [@yxc0915](https://github.com/yxc0915)
- 支持在虚拟机设置中开启「锁定窗口宽高比」，窗口模式下按当前分辨率比例缩放窗口，避免出现黑边。 — [@reiasu2](https://github.com/reiasu2)

### 体验优化

- 启用自动安装或首启预配置时移除表单内协议开关，点击「创建」或「开始自动安装」后改为弹窗确认 Apple 软件许可协议，同意后直接进入后续步骤，同时为预置本地账户字段补充行内校验提示。 — [@icaruszezen](https://github.com/icaruszezen)
- 重构桌面端界面布局，新增虚拟机总览、全局命令面板（Ctrl+K）、工作台右侧非模态设置与活动时间线、两步建机向导、单列镜像列表，以及统一的建机默认计划与虚拟机活动事件接口。 — [@Nwflower](https://github.com/Nwflower)
- 「本机」和首次安装向导分开显示 x86-64 与 ARM64 运行时。未安装 ARM64 运行时也能找到下载和导入入口。 — [@yxc0915](https://github.com/yxc0915)
- 侧边栏的「内核」项在宿主机就绪后不再显示状态圆点，需要处理时仍显示圆点。 — [@luluandpipi](https://github.com/luluandpipi)

### 问题修复

- Windows 镜像页支持下载或选择本地 ARM 恢复镜像。首次恢复期间如果 SystemOS 传输中断，可再次启动虚拟机重试。 — [@yxc0915](https://github.com/yxc0915)
- 宿主拖放队列已满而丢弃最旧事件时，现在会向宿主发送失败回执，不再静默丢弃。 — [@goul4rt](https://github.com/goul4rt)
- 离线安装包断点续传时重新下载损坏的数据块，串行下载会拒绝长度不符的响应，避免覆盖相邻数据。 — [@reiasu2](https://github.com/reiasu2)
- 修复插件 Sidecar 无响应时可能卡住应用关闭的问题。 — [@reiasu2](https://github.com/reiasu2)
- 客户端自更新后若新版无法启动，会自动恢复原有程序文件，并在恢复失败时报告原因。 — [@reiasu2](https://github.com/reiasu2)
- 修复设置保存切换竞态、删除虚拟机时过早擦除配置盘以及运行时替换前缺少必需文件校验与中断恢复的问题。 — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- 修复 Windows 仅报告两档效率档时对 Intel 混合处理器（如 Core Ultra X7 358H 及同类机型）低功耗 E 核的识别，使自动亲和性可以避开低功耗 E 核，并在 `doctor` 文本输出中展示低功耗 E 核。 — [@reiasu2](https://github.com/reiasu2)
- 修复 Intel macOS 虚拟机的 QCOW2 磁盘信息带有格式和控制器时，恢复点入口不显示的问题。 — [@Forensax](https://github.com/Forensax)
- 桥接模式下客体暂时不接收数据时保持转发通道，不再因写超时断开重连。开机闪退的完全修复还需要包含 QEMU 修复的运行时。[#241](https://github.com/Nwflower/Reims-Go/issues/241) — [@gdufe-GMTech](https://github.com/gdufe-GMTech)
- 插件图标的 SVG 文本含有小写后字节长度会变化的字符（如 İ、K）时，安装或扫描插件不再崩溃，图标也不再被截断。 — [@imssurya](https://github.com/imssurya)
- 修复虚拟机休眠与恢复在 QMP 超时、断连或取消时的状态恢复逻辑，避免恢复后误杀运行中虚拟机或卡在暂停态，并修复停止虚拟机失败时提前撤掉冷重启监听与状态监控的问题。 — [@reiasu2](https://github.com/reiasu2)
- 首次启动在「选择数据目录」中输入自定义路径时，界面不再随按键上下抖动。 — [@l5z12](https://github.com/l5z12)
- Windows 更新显卡驱动后，如果旧驱动文件仍在却无法加载，启动虚拟机时会尝试匹配同一驱动包的新路径，并在匹配唯一时自动重试一次。 — [@yxc0915](https://github.com/yxc0915)

### 安全

- 排障包和错误详情现在会隐去 OpenCore 日志中 `its serial is` 后的序列号，以及 `qemu.log` 中 `file:`、`unix:` 前缀后的本机 Windows 路径（[#240](https://github.com/Nwflower/Reims-Go/issues/240)）。 — [@OpenLucasKaka](https://github.com/OpenLucasKaka)

<h3 id="en-v0.3.0">New Features</h3>

- Create ARM macOS VMs from an Apple IPSW and carry the first start automatically through headless disk restore and both restarts to the Setup Assistant window in the desktop app and CLI. — [@yxc0915](https://github.com/yxc0915)
- Move the data folder from Settings once all VMs are shut down. Migrated data is removed from the old folder after the switch. — [@ELDment](https://github.com/ELDment)
- Add an opt-in GitHub China mirror acceleration setting with preset mirrors, custom HTTPS proxy URLs, and a one-click connection test. — [@yxc0915](https://github.com/yxc0915)
- Add a Lock window aspect ratio option in VM settings to resize the window proportionally to the current resolution and avoid black bars. — [@reiasu2](https://github.com/reiasu2)

### Improvements

- Replace the inline Apple Software License Agreement toggle in the Create VM wizard and VM auto-install panel with a confirmation dialog on Create or Start auto-install that proceeds immediately upon acceptance, and add inline validation feedback for pre-configured local account fields. — [@icaruszezen](https://github.com/icaruszezen)
- Redesigned the desktop interface with a VM overview grid, global command palette (Ctrl+K), non-modal workbench inspector and activity timeline, two-step creation wizard, single-column image catalog, and unified backend create-plan and VM activity APIs. — [@Nwflower](https://github.com/Nwflower)
- The host page and setup wizard now show separate x86-64 and ARM64 runtime sections, with ARM64 download and import actions available before installation. — [@yxc0915](https://github.com/yxc0915)
- The sidebar Engine entry no longer shows a status dot once the host is ready, and still shows one when attention is needed. — [@luluandpipi](https://github.com/luluandpipi)

### Bug Fixes

- On Windows, download or select an ARM restore image from Images. If the SystemOS transfer is interrupted during restore, start the VM again to retry. — [@yxc0915](https://github.com/yxc0915)
- Notify the host with a failed acknowledgement when the oldest pending drop event is discarded because the guest drop queue is full, instead of dropping it silently. — [@goul4rt](https://github.com/goul4rt)
- Redownload damaged blocks when resuming offline installer downloads and reject serial responses of the wrong length to prevent overwriting adjacent data. — [@reiasu2](https://github.com/reiasu2)
- Fix an unresponsive plugin Sidecar potentially hanging the app during shutdown. — [@reiasu2](https://github.com/reiasu2)
- Automatically restore the original application files when the updated client fails to launch, and report any restoration failure. — [@reiasu2](https://github.com/reiasu2)
- Fix VM settings save races on VM switch, defer provisioning image wipes until CoW and shared-directory delete checks pass, and validate required runtime files and recover interrupted replacement backups. — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- Fix low-power E-core detection on Windows for Intel hybrid CPUs (such as the Core Ultra X7 358H and similar SKUs) when Windows reports only two efficiency classes, allowing automatic CPU affinity to avoid LP-E cores and showing LP-E cores in `doctor` text output. — [@reiasu2](https://github.com/reiasu2)
- Show restore points for Intel macOS VMs when the QCOW2 disk description includes the format and controller. — [@Forensax](https://github.com/Forensax)
- Keep the bridge forwarding channel open when the guest is temporarily not receiving instead of dropping it on a write timeout. Fully fixing the boot crash needs a runtime that carries the QEMU fix. [#241](https://github.com/Nwflower/Reims-Go/issues/241) — [@gdufe-GMTech](https://github.com/gdufe-GMTech)
- Installing or scanning a plugin no longer crashes, and its icon is no longer cut off, when the icon's SVG text has characters whose lowercase form has a different byte length (such as İ or K). — [@imssurya](https://github.com/imssurya)
- Harden VM suspend and resume recovery across QMP timeouts, disconnects, and cancellations to avoid killing a running guest or leaving it paused, and keep the cold-reboot watcher and VM monitor active when stopping a VM fails. — [@reiasu2](https://github.com/reiasu2)
- Stop the Choose a data folder screen from shaking vertically while typing a custom path on first launch. — [@l5z12](https://github.com/l5z12)
- When a Windows graphics update leaves an unusable Vulkan manifest behind, VM startup retries once if it finds a unique replacement in the same driver package. — [@yxc0915](https://github.com/yxc0915)

### Security

- Diagnostics bundles and error details now hide the serial number after `its serial is` in OpenCore logs and the local Windows path after a `file:` or `unix:` prefix in `qemu.log` ([#240](https://github.com/Nwflower/Reims-Go/issues/240)). — [@OpenLucasKaka](https://github.com/OpenLucasKaka)

## v0.2.16 — 2026-12-07

[中文](#cn-v0.2.16) | [English](#en-v0.2.16)

<h3 id="cn-v0.2.16">新增功能</h3>

- Apple 芯片 Mac 的实验性源码构建新增原生 macOS 虚拟机后端，可用本地 `.ipsw` 创建虚拟机并在独立窗口启动和关机。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟机可在冷启动时自动选用当前目标显示器的推荐分辨率。 — [@reiasu2](https://github.com/reiasu2)
- 新增默认启用的官方内置「macOS 自动装机助手」插件（`builtin.macos.autoinstall`）、AI 受控会话可视化、键鼠接管与画面防误触锁定、受保护阶段确认机制、macOS 离线首启预配置（跳过设置助理）以及自动装机宿主扩展能力。内置自动装机插件采用纯本地 Windows OCR（支持按需下载或离线校验导入 RapidOCR ONNX 备选模型）与声明式规则推进恢复终端安装、跨重启等待、退出恢复并重启与设置助理，截屏与密码均不离开本机，且可在「插件」页随时停用并立即结束会话、零残留隐藏入口。虚拟机处于安装或恢复阶段时，自动化截图与键鼠输入均需经主窗口弹窗授权（支持 10/30/60 分钟或直到离开阶段，仅存内存）；拒绝授权或插件权限不足导致自动化脚本未运行时，自动中止会话、清理临时凭证并兜底展示原版手动安装引导；操作期间在侧栏、详情页、系统托盘与虚拟机窗口浮层显示受控状态并提供暂停与停止按钮，支持物理键鼠接管暂停（可在设置页调整恢复时长）与防误触输入锁定模式。内置 macOS 离线安装新增按虚拟机隔离的只读预配置卷（新建向导与 `vm provision` 命令行均可选启用，与自动恢复安装独立开关、无插件亦可独立使用），仅在内存中派生加盐 PBKDF2 密码哈希（不落盘明文、不启自动登录），经原生 OpenDirectory 接口或离线目录属性表创建管理员、跳过设置助理与键盘设置助理并按需预装 Guest Tools，退出恢复模式或删机时自动覆零清理。插件契约升级为 `pluginApi 1.3.0` 和 `uiApi 2.2.0`，新增 `contributes.autoInstallers` 通用自动装机扩展点、`vm autoinstall` 命令行、归一化区域无损 PNG 截图、`host/vm.finishInstall`、`host/vm.restart`、`host/vm.telemetry`、`host/ui.confirm`、`host/session.*`、`vm/phaseChanged` 以及 `host/download.start` 超时与自定义镜像二次确认（[#103](https://github.com/Nwflower/Reims-Go/issues/103)、[#105](https://github.com/Nwflower/Reims-Go/issues/105)、[#129](https://github.com/Nwflower/Reims-Go/issues/129)）。 — [@icaruszezen](https://github.com/icaruszezen)
- Apple 芯片 Mac 可在镜像页或新建向导内从 Apple 下载兼容恢复镜像，支持暂停续传，并使用系统原生的红黄绿窗口按钮。 — [@Nwflower](https://github.com/Nwflower)
- 支持在 Windows x86-64 上使用 Stambha 实验运行时启动 ARM macOS。导入配套运行时后，可从已有的启动介质和虚拟磁盘创建虚拟机。 — [@yxc0915](https://github.com/yxc0915)

### 体验优化

- 支持在同一个 Windows 运行时包中切换默认图形模式和 Wire 2 兼容模式。选择原版 2df30ff 时，客户端会校验原包并使用内置的兼容修复。 — [@yxc0915](https://github.com/yxc0915)
- 日志栏新增「导出排障包」入口，导出后弹出引导窗口展示自动检查结论与环境摘要，支持一键复制 `.zip` 压缩包文件或打开位置；框选多行「活动」日志时自动合并为单行格式，复制大段日志前提示导出排障包避免刷屏。 — [@reiasu2](https://github.com/reiasu2)
- macOS 的「虚拟机」「视图」和「帮助」移至屏幕顶部的系统菜单栏，Windows 保留窗口内菜单。 — [@Nwflower](https://github.com/Nwflower)
- 在插件市场点击安装或更新时直接使用市场推荐的最新版本。 — [@cosimawei](https://github.com/cosimawei)
- Apple 芯片 Mac 的实验版改用独立的 Nivfold 运行器，支持安全取消安装，并在保存时检查宿主和客体的 CPU 与内存要求。 — [@Nwflower](https://github.com/Nwflower)
- 应用内更新改为优先下载已校验的 `.zip` 压缩包（更新流量减少约 62%），并优化物理桥接转发吞吐与离线安装镜像 PBZX 并发解压速度。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- Apple 芯片 Mac 的恢复镜像目录查询支持重试与 Apple 官方来源回退，原生红黄绿按钮与标题栏菜单纵向对齐。 — [@Nwflower](https://github.com/Nwflower)
- 修复 macOS 上的开发构建，并防止关闭窗口时把应用隐藏到不存在的托盘。内置虚拟机运行时仍仅支持 Windows x64。 — [@Nwflower](https://github.com/Nwflower)
- Mac 客户端使用系统采样显示宿主机内存，不再误报内存满载，并修复无法显示的插件 SVG 图标。 — [@Nwflower](https://github.com/Nwflower)
- macOS 的应用、编辑和窗口菜单跟随当前界面语言，应用菜单统一显示 Reims-Go。 — [@Nwflower](https://github.com/Nwflower)
- 在 macOS 上使用本机 QQ 打开交流群邀请；不能直接打开时仍可打开邀请页。虚拟机的 SSH 入口也可在 Mac 的终端中打开。 — [@Nwflower](https://github.com/Nwflower)
- macOS 恢复镜像校验暂时失败后可继续重试，启动虚拟机时会等待读取状态，宿主机诊断会同时显示原生虚拟化和常规诊断信息。 — [@Nwflower](https://github.com/Nwflower)
- 移动硬盘换盘符后，即使旧版已保存新的数据目录，客户端启动或重新选择目录时仍会修复默认位置虚拟机的旧路径。([#181](https://github.com/Nwflower/Reims-Go/issues/181)) — [@Nwflower](https://github.com/Nwflower)
- 虚拟机的 Vulkan 清单丢失或无法枚举显卡时，客户端会保存唯一匹配的新清单，找不到时改为自动选卡，再继续启动。 — [@Nwflower](https://github.com/Nwflower)
- 修复 ARM macOS 虚拟机在桌面或登录窗口从客户端请求正常关机时可能超时的问题。 — [@yxc0915](https://github.com/yxc0915)

### 移除

- 移除按虚拟机设置的修饰键重映射和「拦截宿主机全局热键」。升级后，原有设置停止生效，虚拟机恢复默认按键处理。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 滚动开发版仅在合入主分支的提交标题包含 `#` 且不包含 `docs` 时自动构建。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.16">New Features</h3>

- The experimental Apple silicon source build can create macOS VMs from local `.ipsw` restores, start them with a separate viewer, and shut them down. — [@Nwflower](https://github.com/Nwflower)
- VMs can automatically use the target monitor's recommended resolution on cold start. — [@reiasu2](https://github.com/reiasu2)
- Add the default-enabled official built-in macOS Auto-Install Assistant plugin (`builtin.macos.autoinstall`), AI remote-control session visibility, physical input takeover and optional VM input lock, protected-phase confirmation, offline macOS first-boot provisioning (Setup Assistant skip), and generic auto-installer host foundations. The built-in auto-install plugin drives Recovery terminal installation, cross-reboot monitoring, exit recovery and restart, and Setup Assistant purely locally via Windows OCR (with optional user-confirmed RapidOCR ONNX fallback or SHA-256-verified offline bundle import) and declarative rules without sending screenshots or secrets off-device, and can be disabled in Plugins with immediate session teardown and zero UI residue. While a VM is in the installer or recovery phase, automated screenshots and input require an in-memory host confirmation grant (10/30/60 minutes or until phase exit); denying confirmation or plugin permissions when automation scripts cannot run aborts the session, wipes temporary credentials, and falls back to showing the original manual installation guide; active sessions appear in the sidebar, VM page, system tray, and a Win32 VM-window overlay with Pause and Stop controls, supporting physical takeover pause (with a configurable resume delay in Settings) and input-locked client shielding. Built-in offline macOS installation adds an opt-in per-VM read-only provisioning disk (independent of recovery auto-install in the Create Wizard and `vm provision` CLI, usable without plugins) that hashes passwords in memory via salted PBKDF2 (never writing plaintext passwords or auto-login), creates the local admin through native OpenDirectory or offline dslocal plists, skips Setup Assistant and Keyboard Setup Assistant, stages Guest Tools, and securely wipes the image on finish_install or VM deletion. The contracts move to `pluginApi 1.3.0` and `uiApi 2.2.0`, adding the generic `contributes.autoInstallers` extension point, `vm autoinstall` CLI subcommands, normalized-region PNG screenshots, `host/vm.finishInstall`, `host/vm.restart`, `host/vm.telemetry`, `host/ui.confirm`, `host/session.*`, `vm/phaseChanged`, and `host/download.start` connect/stall timeouts plus SHA-256-pinned custom mirror confirmation ([#103](https://github.com/Nwflower/Reims-Go/issues/103), [#105](https://github.com/Nwflower/Reims-Go/issues/105), [#129](https://github.com/Nwflower/Reims-Go/issues/129)). — [@icaruszezen](https://github.com/icaruszezen)
- Download a compatible Apple restore image with pause and resume in Images or New VM on Apple silicon, and use the native macOS window controls. — [@Nwflower](https://github.com/Nwflower)
- Run ARM macOS on Windows x86-64 with the Stambha preview runtime. Import the matching runtime to create a VM from existing boot media and a virtual disk. — [@yxc0915](https://github.com/yxc0915)

### Improvements

- Switch between the default graphics mode and Wire 2 compatibility in one Windows runtime package. Selecting the original 2df30ff runtime verifies that installation and uses the bundled compatibility fixes. — [@yxc0915](https://github.com/yxc0915)
- Add an Export diagnostics button to the log bar and open a guidance dialog after export with automatic checks, an environment summary, Show in folder, and one-click `.zip` file copy; normalize multi-line Activity log selections into single lines and prompt before copying long log output. — [@reiasu2](https://github.com/reiasu2)
- Move VM, View, and Help to the macOS system menu bar and keep them in the app window on Windows. — [@Nwflower](https://github.com/Nwflower)
- Install or update directly to the latest version offered by the plugin market. — [@cosimawei](https://github.com/cosimawei)
- The experimental Apple silicon build uses the standalone Nivfold runner, supports cooperative installation cancellation, and checks host and guest CPU and memory requirements before saving settings. — [@Nwflower](https://github.com/Nwflower)
- Download verified `.zip` release archives for in-app updates (~62% smaller update downloads), reduce per-packet allocations in the packet bridge, and parallelize PBZX chunk decompression for offline installer packages. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Retry Apple silicon restore catalog queries with an official Apple fallback, and vertically align the native window controls with the title bar menus. — [@Nwflower](https://github.com/Nwflower)
- Fix development builds on macOS and prevent the window from hiding to an unavailable tray. The built-in VM runtime still requires Windows x64. — [@Nwflower](https://github.com/Nwflower)
- Show sampled host memory on macOS instead of reporting full memory use, and fix plugin SVG icons that failed to render. — [@Nwflower](https://github.com/Nwflower)
- Match the macOS application, Edit, and Window menus to the selected interface language and show Reims-Go as the application name. — [@Nwflower](https://github.com/Nwflower)
- Open QQ group invites with the installed QQ app on macOS, with the invite page as a fallback. Open VM SSH sessions in the Mac terminal. — [@Nwflower](https://github.com/Nwflower)
- Retry temporary macOS restore image verification failures without redownloading, tolerate transient VM startup status errors, and show native virtualization alongside standard host diagnostics. — [@Nwflower](https://github.com/Nwflower)
- Repair stale paths for VMs in the default location when the client opens or reselects a data folder after an external drive changes letters, even if an older version already saved the new folder. ([#181](https://github.com/Nwflower/Reims-Go/issues/181)) — [@Nwflower](https://github.com/Nwflower)
- If a VM's Vulkan manifest is missing or cannot enumerate GPUs, the client saves the only matching replacement if one exists, otherwise selects Automatic, then continues startup. — [@Nwflower](https://github.com/Nwflower)
- Fix graceful shutdown of ARM macOS VMs from the desktop or login window. — [@yxc0915](https://github.com/yxc0915)

### Removals

- Remove per-VM modifier-key remapping and host global shortcut blocking. Existing settings stop taking effect after upgrading, and VMs return to default keyboard handling. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Automatically build rolling Dev releases only when the commit title on the main branch contains `#` and does not contain `docs`. — [@Nwflower](https://github.com/Nwflower)

## v0.2.15 — 2026-12-05

[中文](#cn-v0.2.15) | [English](#en-v0.2.15)

<h3 id="cn-v0.2.15">问题修复</h3>

- 插件退出或长时间不再调用后，宿主替它抬起按住的输入时若释放失败会自动重试，不再让修饰键一直卡在客体里。释放期间插件新按下的键不会被误抬起，也不会从宿主记录中丢失。 — [@Nwflower](https://github.com/Nwflower)
- 主运行时发布仓库无法访问时，自动从 `Nwflower/Reims-Go` 检查可用运行时。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.15">Bug Fixes</h3>

- When the host lifts input a plugin left held and that release fails, it now retries instead of leaving a modifier stuck in the guest. A key the plugin pressed while a release was in flight is no longer lifted by mistake or dropped from the host's record. — [@Nwflower](https://github.com/Nwflower)
- Check `Nwflower/Reims-Go` for available runtimes when the primary runtime release repository is unavailable. — [@Nwflower](https://github.com/Nwflower)

## v0.2.14 — 2026-12-05

[中文](#cn-v0.2.14) | [English](#en-v0.2.14)

<h3 id="cn-v0.2.14">新增功能</h3>

- 为 Windows Q35 虚拟机新增原生块设备直通模式（支持物理磁盘或分区就地挂载、`--disk-cache` 主机缓存策略配置，以及配合便携运行时新版 QEMU 的 Win32 原生 IOCP/WHPX/NVMe 性能优化）。 — [@yxc0915](https://github.com/yxc0915)
- `pkg/pluginsdk` 新增虚拟机与控制台方法，插件无需自写 JSON-RPC 客户端即可列出和操作虚拟机、截图、按键、键入文本与敏感设置、抬起仍按住的输入。宿主未在握手中宣告的方法会在发送前被拒绝，宿主返回的 JSON-RPC 错误码也会保留给调用方。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 应用内更新改为直接读取 GitHub Releases 接口返回的 `assets[].digest` 校验安装包 SHA-256，不再额外下载 `SHA256SUMS.txt`（该文件计划在 v0.3 退役）。 — [@Nwflower](https://github.com/Nwflower)
- 将「剪贴板互通」的全部配置项从虚拟机设置迁移到插件页的插件配置中统一管理，并在升级时按显式关闭与更严格限制优先的规则自动迁移旧的单虚拟机配置。 — [@Nwflower](https://github.com/Nwflower)
- MCP 插件接口按连接区分会话，客户端断开后会通知插件释放仍按住的输入；截图支持按源分辨率裁剪局部区域，按键支持单独按住和松开，关机支持强制停止，读取恢复点列表只需读取权限。 — [@Nwflower](https://github.com/Nwflower)
- 插件支持在清单中声明颜色令牌与 SVG 前景图标并迁移全部内置插件，插件页新增「上架插件」入口，市场卡片展示 GitHub Star 数与下载量，语言包脚手架默认仅生成目标语言标题与精简描述。 — [@Nwflower](https://github.com/Nwflower)
- 插件日志并入应用日志并标明插件包名，不再使用单独的日志窗口。 — [@Nwflower](https://github.com/Nwflower)
- 插件市场不再隐藏 Alpha 通道插件（改为展示 `Alpha` 标签），安装与更新时弹出版本选择清单，支持按综合（发布日与下载量）、Star、下载量与最新发布排序，并将带主页的插件标题设为可跳转超链接。 — [@Nwflower](https://github.com/Nwflower)
- 已安装插件的安全扫描结论改为在权限提示中显示。 — [@Nwflower](https://github.com/Nwflower)
- 插件自带的设置面板改为从该插件的设置按钮打开，不再排在插件页底部。 — [@Nwflower](https://github.com/Nwflower)
- 下载速度低于 1 MB/s 时改以 KB/s 显示，精简关于页与更新通道文案，默认同步宿主机内存规格并将外观与语言设置分组置顶，更新检查按通道缓存 5 分钟且切换通道时不再禁用控件。 — [@Nwflower](https://github.com/Nwflower)
- 新建虚拟机时在左侧栏显示正在创建的条目，并在主界面直接展示创建进度、步骤说明与取消入口 (#120)。 — [@Nwflower](https://github.com/Nwflower)
- 插件宿主接口新增统一目录，每个 `host/*` 方法的权限与请求、结果字段只定义一次，宿主、SDK 与插件共用。键入敏感设置不再只对官方 MCP 插件开放，任何持有 `qmp:write` 且用户已按虚拟机授权访问的插件都可使用，宿主只键入该插件自己的设置且不返回明文。恢复点还原对已授权访问的虚拟机开放，克隆名称由插件自定。 — [@Nwflower](https://github.com/Nwflower)
- 插件在客体里按住键或鼠标键后退出、停用或两分钟不再调用时，宿主会替它抬起，虚拟机不再卡在修饰键按下的状态。按住按键时可同时带修饰键，截图宽度超出支持范围时会被收进范围内而不是被拒绝。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复在处理器核心弹窗中勾选核心、切换模式或调整 EcoQoS 开关后，未保存前因后台状态刷新自动跳回旧配置的问题。 — [@reiasu2](https://github.com/reiasu2)
- 适配新版运行时移除 `reims-ctl set --capture` 参数，按运行时能力隐藏「点击窗口时捕获键鼠」并避免新建、克隆与保存设置报错，同时将修饰键状态行独立显示并明确「拦截宿主机全局热键」用途与立即生效说明。 — [@reiasu2](https://github.com/reiasu2)
- 手动打开更高版本的 Windows 客户端时，自动退出正在运行的旧客户端并在原位置更新，原来的快捷方式仍可使用。 — [@yxc0915](https://github.com/yxc0915)
- 修复克隆虚拟机没有主机 SSH 端口转发的问题。源虚拟机开启端口转发时，克隆出的虚拟机现在会占用源端口之后的一个空闲端口，因此 MCP 临时会话与克隆上的 SSH 相关工具（`guest_exec`、`guest_wait_ready`、`test_run` 等）可以正常连接客体。源虚拟机未开启转发时克隆仍不开启。 — [@Nwflower](https://github.com/Nwflower)
- 修复 MCP 临时克隆无法自动输入登录密码、SSH 用户名常为空的问题。克隆不保存自己的虚拟机设置，现在它读取 `login_password` 和 `username` 时会回退到来源虚拟机，且仅在来源虚拟机仍开启「允许 AI 访问」时生效；撤销来源的授权后克隆立即失去回退。密码不会复制进克隆，克隆销毁后不留存副本。虚拟机未保存登录密码时，解锁会提示去 MCP 服务设置里填写，而不是返回内部错误。 — [@Nwflower](https://github.com/Nwflower)
- 修复宿主机存在多份 Vulkan ICD 驱动清单或重复枚举同一张显卡时，内核页与虚拟机设置页重复显示同一块显卡且缺失驱动版本号的问题。 — [@Nwflower](https://github.com/Nwflower)
- 清理 macOS 独立应用窗口边角残留的桌面画面。拖动标题栏中部即可移动 Windows 窗口，拖动期间保留上一帧，避免闪出来宾桌面。 — [@yxc0915](https://github.com/yxc0915)
- 修复 Guest Tools 窗口上报进程崩溃导致的「打开独立应用窗口」失败。已有虚拟机请重新安装 Guest Tools，更新至 `v22`。 — [@yxc0915](https://github.com/yxc0915)
- 在 Windows 上从插件市场安装、重装插件或导入本地 ZIP 插件包时，若杀毒软件实时防护短暂占用刚解压的插件可执行文件，自动短暂重试，避免报 `Access is denied` 失败。 — [@reiasu2](https://github.com/reiasu2)
- 修复手动移动数据目录并在设置或首启界面重新选择新目录后，因虚拟机注册表保留旧路径导致无法启动虚拟机的问题。 — [@Nwflower](https://github.com/Nwflower)
- 手动切换到旧版运行时后，在内核页将当前运行时标注为不是最新并提示切换，同时将最新标签标注在实际最新版本旁 (#151)。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.14">New Features</h3>

- Add Windows raw disk/partition in-place mounting and per-VM `--disk-cache` policy support, paired with the Win32 native IOCP AIO, WHPX doorbell/fast-MMIO, and NVMe runtime optimizations. — [@yxc0915](https://github.com/yxc0915)
- Add VM and console methods to `pkg/pluginsdk`, so a plugin can list and control VMs, take screenshots, press keys, type text and secrets and release held input without writing its own JSON-RPC client. A method the host did not advertise in the handshake is refused before it is sent, and the host's JSON-RPC error code reaches the caller. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Verify in-app update downloads directly against the `assets[].digest` SHA-256 returned by the GitHub Releases API instead of fetching `SHA256SUMS.txt` (planned for retirement in v0.3). — [@Nwflower](https://github.com/Nwflower)
- Move all Clipboard Sync settings from VM settings into the plugin configuration on the Plugins page, automatically migrating legacy per-VM settings on upgrade with explicit-off and stricter limits taking precedence. — [@Nwflower](https://github.com/Nwflower)
- The MCP plugin interface now scopes each client connection as its own session and notifies the plugin when a client disconnects so held input is released. Screenshots can crop a region at source resolution, keys can be held and released individually, shutdown can force-stop, and listing restore points needs only read permission. — [@Nwflower](https://github.com/Nwflower)
- Support custom icon tone tokens and monochrome SVG foregrounds in plugin manifests (migrating all built-in plugins), add a Submit plugin button to the Plugins page, display GitHub star and download counts on market cards, and scaffold language packs with concise native-locale metadata. — [@Nwflower](https://github.com/Nwflower)
- Show plugin logs in the app log, labeled with the plugin ID, instead of a separate log window. — [@Nwflower](https://github.com/Nwflower)
- Show Alpha plugins directly in the marketplace with an `Alpha` tag instead of hiding them, open a version picker when installing or updating, add sorting by Recommended (recency + downloads), Stars, Downloads, and Recently updated, and make plugin titles clickable links to their homepage. — [@Nwflower](https://github.com/Nwflower)
- Show the security scan result of installed plugins in their permissions tooltip. — [@Nwflower](https://github.com/Nwflower)
- Open a plugin's own settings panel from its settings button instead of the bottom of the Plugins page. — [@Nwflower](https://github.com/Nwflower)
- Display download speeds below 1 MB/s in KB/s, tighten About page and update channel copy, sync host memory SMBIOS specs by default and move Appearance & language to the top of Settings, cache update checks per channel for 5 minutes, and keep the update channel selector interactive while switching. — [@Nwflower](https://github.com/Nwflower)
- Show in-progress VM creation in the sidebar and display its progress, current step, and cancel action directly in the main view (#120). — [@Nwflower](https://github.com/Nwflower)
- Add one authoritative catalog for the plugin Host API, so each `host/*` method's permissions and request and result fields are defined once and shared by the host, the SDK and plugins. Typing a secret setting is no longer reserved for the official MCP plugin, so any plugin holding `qmp:write` that the user authorized for that VM can use it, and the host only types the plugin's own setting without returning it. Restoring a snapshot works on any authorized VM, and a plugin names its own clones. — [@Nwflower](https://github.com/Nwflower)
- When a plugin leaves a key or a pointer button held in a guest and then exits, is disabled or stops calling for two minutes, the host lifts it, so a VM no longer stays stuck with a modifier down. A held key may carry modifiers, and a screenshot width outside the supported range is brought into range instead of being refused. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Preserve unsaved core selections, mode changes, and EcoQoS toggles in the CPU cores dialog when background host refreshes occur. — [@reiasu2](https://github.com/reiasu2)
- Detect whether the active runtime supports `reims-ctl set --capture` so newer runtimes omit `--capture` during create, clone, and settings updates and hide the retired capture toggle, while moving modifier-key status to its own row and clarifying global host hotkey blocking. — [@reiasu2](https://github.com/reiasu2)
- Opening a newer Windows client now closes the running older client and updates its executable in place so existing shortcuts still work. — [@yxc0915](https://github.com/yxc0915)
- Fix cloned VMs having no host SSH port forward. When the source VM forwards SSH, a clone now takes the next free port after the source port, so SSH-based guest tools such as `guest_exec`, `guest_wait_ready`, and `test_run` work on MCP temporary sessions and other clones. A source without forwarding still yields a clone without one. — [@Nwflower](https://github.com/Nwflower)
- Fix MCP temporary clones failing to type the login password and often reporting an empty SSH username. A clone keeps no VM settings of its own, so reads of `login_password` and `username` now fall back to the source VM, and only while the source still allows AI access; revoking access on the source removes the fallback immediately. The password is never copied into the clone, so disposing it leaves no copy behind. When a VM has no saved login password, unlock now asks you to set it in the MCP Service settings instead of returning an internal error. — [@Nwflower](https://github.com/Nwflower)
- Deduplicate repeated Vulkan physical device entries on the Runtime and VM settings pages when the same GPU is enumerated multiple times. — [@Nwflower](https://github.com/Nwflower)
- Remove stray desktop pixels from the corners of separate macOS app windows. Drag the middle of the title bar to move the Windows window. The last frame stays visible during the move to prevent the guest desktop from flashing through. — [@yxc0915](https://github.com/yxc0915)
- Fix a Guest Tools window reporter crash that prevented macOS apps from opening in separate windows. Reinstall Guest Tools in existing VMs to update to `v22`. — [@yxc0915](https://github.com/yxc0915)
- When installing or reinstalling a plugin from the market or importing a local ZIP package on Windows, briefly retry if real-time antivirus protection holds newly extracted plugin executables open so installation does not fail with `Access is denied`. — [@reiasu2](https://github.com/reiasu2)
- Fix VMs failing to start after moving the data folder and reselecting its new location by updating stale paths in the VM registry. — [@Nwflower](https://github.com/Nwflower)
- Mark the active runtime as not latest with a switch hint when an older runtime is selected on the Engine page, and place the Latest badge on the actual newest installed runtime (#151). — [@Nwflower](https://github.com/Nwflower)

## v0.2.13 — 2026-12-04

[中文](#cn-v0.2.13) | [English](#en-v0.2.13)

<h3 id="cn-v0.2.13">新增功能</h3>

- 支持在 Windows 与 macOS 虚拟机之间复制粘贴文件和文件夹。Windows 中剪切的文件可粘贴到 macOS，原文件和剪切状态会保留。可在插件页或虚拟机设置中调整文件同步和传输上限。已有虚拟机可更新至 Guest Tools `v21`，一并获得双向文件同步和最新拖放修复。 [#108](https://github.com/Nwflower/Reims-Go/pull/108) — [@YinLiaoCo](https://github.com/YinLiaoCo), [@staytomorrow](https://github.com/staytomorrow), [@yxc0915](https://github.com/yxc0915)
- 可在设置中开启快捷键，在虚拟机窗口内切换无边框全屏。默认关闭，默认组合键为 `Ctrl+Shift+F`，可自行录制。 — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- 支持由插件接入非 macOS 虚拟机，可在客户端查看其状态，并通过 SSH、WSL、远程桌面、Hyper-V 连接或 ADB 打开。插件契约升级为 `pluginApi 1.2` 和 `uiApi 2.1`，并公开 `pkg/drivertest` 契约测试套件（[#74](https://github.com/Nwflower/Reims-Go/issues/74)）。 — [@icaruszezen](https://github.com/icaruszezen), [@Nwflower](https://github.com/Nwflower)
- 启用内置的「macOS 应用窗口」插件后，可从运行中的虚拟机菜单把单屏 macOS 客体的前台应用打开为 Windows 无边框窗口，并在宿主与客体之间复制粘贴。 [#118](https://github.com/Nwflower/Reims-Go/pull/118) — [@yxc0915](https://github.com/yxc0915)
- 沙箱页面插件新增四种视图位置、宿主表单与导航、虚拟机和设置访问、授权文件读写、任务进度、受控网络请求及事件订阅，并支持确认、复制、外链和私有存储。 — [@Nwflower](https://github.com/Nwflower)
- 「内核」页新增 QEMU ASLR 开关，默认关闭。启用后，虚拟机冷启动时可能恢复 Dock 图标。规则随运行时版本切换，关闭时仅移除自动添加的规则。 — [@ELDment](https://github.com/ELDment)
- 「设置」页新增默认关闭的「Hyper-V 启动切换」选项，开启后可确认切换 Windows Hypervisor 下次启动状态以兼容独占模式的 VMware，并在「内核」页区分 Hypervisor 关闭与 BIOS 虚拟化未开启。 [#122](https://github.com/Nwflower/Reims-Go/issues/122) — [@Dnyo666](https://github.com/Dnyo666)

### 体验优化

- 运行时改从 `reims-go/reims-vgpu` 下载。`REIMS_GO_RELEASES_REPO` 现在只影响应用更新，运行时仓库改用 `REIMS_GO_RUNTIME_RELEASES_REPO` 指定。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复 macOS 剪贴板含有无法读取的格式时，无法粘贴从 Windows 复制的文件的问题。 — [@YinLiaoCo](https://github.com/YinLiaoCo)
- 修复虚拟机交互期间的启停、挂起和截图输入竞争，清理桌面重启后遗留的 MCP 临时虚拟机，并确保 MCP 控制通道在长请求、输入结束和请求失败时正确传递响应。登录密码通过键盘输入，不再经过客体剪贴板。 — [@bvzrays](https://github.com/bvzrays)
- 文件拖放通过 WebDAV 挂载导入文件，而 Guest Tools 后台以 `sh` 运行。修复全新 macOS 虚拟机首次拖放时未弹出 `sh`「网络宗卷」授权提示导致失败的问题；若权限被拒，拖放会立即提示「文件拖放受限」并在连接卡显示开启路径。开启权限后，拖入访达窗口或照片时会自动重挂仍无法获取文件引用的陈旧挂载；其他挂载故障及文件剪贴板仍保留下载兜底。已有虚拟机需将 Guest Tools 更新至 `v21`。 — [@YinLiaoCo](https://github.com/YinLiaoCo)
- Windows 文件复制到 macOS 时，挂载文件不可读会改用下载回退。诊断报告会记录客体确认写入文件剪贴板的次数。 — [@yxc0915](https://github.com/yxc0915)
- 修复 QEMU 的 Metal 精度提示误标为错误，避免这些提示增加未读错误计数。 — [@yxc0915](https://github.com/yxc0915)
- 修复放入默认共享文件夹的文件在虚拟机中不显示或同步过慢的问题，移动便携目录后共享文件夹也会使用新位置。升级后需在虚拟机内重新安装 Guest Tools。 — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- 清理无法恢复的挂起残留，并在 Windows 短暂占用文件时重试封存和清理。挂起和恢复支持存放在长路径下的虚拟机。已有可恢复状态时，启动会提示先恢复或放弃该状态。 [#109](https://github.com/Nwflower/Reims-Go/pull/109) — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- 修复物理网卡绑定 Hyper-V 外部虚拟交换机后无法启用 Npcap 桥接的问题，自动使用关联管理虚拟网卡的地址转发宿客流量。 — [@ssdsl0126](https://github.com/ssdsl0126)
- 修复文件同步或 WebDAV 挂载耗时较长时，虚拟机中的 Win → ⌘ 快捷键意外打开 Windows 开始菜单的问题。 — [@reiasu2](https://github.com/reiasu2)
- 修复 MCP 创建临时 macOS 虚拟机时的名称校验错误，并开放已授权虚拟机的挂起和恢复操作。 — [@Nwflower](https://github.com/Nwflower)
- 在插件列表和设置中提示当前运行时不支持的插件设置。 — [@cosimawei](https://github.com/cosimawei)
- 修复插件设置中的已保存密钥在清空后仍显示旧掩码，以及连续修改同一设置时保存顺序错乱的问题。 — [@bvzrays](https://github.com/bvzrays)
- 修复分段选项在保存期间短暂禁用后，当前选项的高亮可能消失的问题。 — [@Nwflower](https://github.com/Nwflower)
- 从命令行启动虚拟机失败时，一并显示 Guest Tools 和网络相关的日志。 — [@Nwflower](https://github.com/Nwflower)
- 修复删除虚拟机后可能因文件句柄占用残留旧目录并在重建同名虚拟机时报错的问题。删除前先等待日志监控退出并关闭桥接通道，注销后目录仍被短暂占用时自动重试清理；同时在新建向导、命令行与克隆前提前校验目标目录是否非空，避免保留文件或残留目录拖到建机阶段才失败。删除和清理残留目录前检查其中是否有其他已注册虚拟机的数据。 — [@icaruszezen](https://github.com/icaruszezen), [@Nwflower](https://github.com/Nwflower)
- 修复只用名称指定虚拟机时读不到 SSH 端口等设置的问题。智能体工具此前会因此误报未启用 SSH 端口转发。 — [@Nwflower](https://github.com/Nwflower)

### 移除

- 主题清单不再支持从未生效的 `sounds` 字段。带交互脚本的主题可以自行播放提示音。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 新建 Issue 后自动提示补充信息、疑似重复和提交位置，并定期诊断代码、创建改进 Issue。 — [@Nwflower](https://github.com/Nwflower)
- PR 自动审查改用 OpenCodeReview，支持隔离的只读仓库分析、跨提交增量审查和即时 CI 状态。 — [@Nwflower](https://github.com/Nwflower)
- 提高 PR 自动审查的 token 预算，部分任务出错时仍发布已完成的审查结果。 — [@Nwflower](https://github.com/Nwflower)
- 自动审查要求说明缺陷触发条件、实际后果和代码证据，并在摘要中显示覆盖状态。 — [@Nwflower](https://github.com/Nwflower)
- 自动审查意见优先说明触发条件和实际后果，默认省略代码建议。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.13">New Features</h3>

- Copy and paste files and folders between Windows and macOS VMs. Pasting files cut in Windows into macOS preserves the original files and the Windows cut state. Adjust file sync and transfer limits in the plugin or VM settings. Update Guest Tools to `v21` in existing VMs for bidirectional file sync and the latest drag-and-drop fixes. [#108](https://github.com/Nwflower/Reims-Go/pull/108) — [@YinLiaoCo](https://github.com/YinLiaoCo), [@staytomorrow](https://github.com/staytomorrow), [@yxc0915](https://github.com/yxc0915)
- Add an optional shortcut in Settings to toggle borderless full screen from the VM window. It is off by default, uses `Ctrl+Shift+F`, and can be customized. — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- Let plugins add non-macOS VMs, with their state shown in the app and access through SSH, WSL, Remote Desktop, VMConnect, or ADB. The plugin contracts move to `pluginApi 1.2` and `uiApi 2.1`, and the `pkg/drivertest` contract test suite is public ([#74](https://github.com/Nwflower/Reims-Go/issues/74)). — [@icaruszezen](https://github.com/icaruszezen), [@Nwflower](https://github.com/Nwflower)
- Enable the built-in macOS App Windows plugin to open the foreground app from a running, single-display macOS VM in a borderless Windows window, with copy and paste between host and guest. [#118](https://github.com/Nwflower/Reims-Go/pull/118) — [@yxc0915](https://github.com/yxc0915)
- Add four view locations, host forms and navigation, VM and settings access, authorized file I/O, task progress, controlled HTTP requests, and event subscriptions to sandboxed plugins, alongside confirmations, clipboard copy, external links, and private storage. — [@Nwflower](https://github.com/Nwflower)
- Add an opt-in QEMU ASLR switch on the Engine page. It may restore missing Dock icons after a cold start. Rules follow the selected runtime. Turning it off removes only Reims-Go's rules. — [@ELDment](https://github.com/ELDment)
- Add an opt-in Hyper-V boot switch in Settings to toggle Windows Hypervisor launch on next boot for exclusive-mode VMware coexistence, and distinguish hypervisor launch off from disabled BIOS virtualization on the Engine page. [#122](https://github.com/Nwflower/Reims-Go/issues/122) — [@Dnyo666](https://github.com/Dnyo666)

### Improvements

- Runtimes are now downloaded from `reims-go/reims-vgpu`. `REIMS_GO_RELEASES_REPO` now only affects app updates; set the runtime repository with `REIMS_GO_RUNTIME_RELEASES_REPO`. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Fix pasting files copied from Windows when the macOS clipboard contains an unreadable format. — [@YinLiaoCo](https://github.com/YinLiaoCo)
- Fix races between VM lifecycle and console operations, clean up orphaned MCP temporary VMs after desktop restarts, and preserve MCP control-channel responses during long requests, input shutdown, and request failures. Login passwords are entered as keystrokes without passing through the guest clipboard. — [@bvzrays](https://github.com/bvzrays)
- File drops transfer files over a WebDAV mount read by the Guest Tools background agent (`sh`). macOS now prompts for `sh` Network Volumes access when needed during a drop. If access is denied, drops fail immediately with a File drop limited toast and a Connection card notice showing where to enable it. After access is granted, drops into Finder windows or Photos automatically remount stale WebDAV mounts whose file references are unavailable. Other mount failures and file clipboard sync keep download fallback. Update Guest Tools to `v21` in existing VMs. — [@YinLiaoCo](https://github.com/YinLiaoCo)
- When Windows clipboard files cannot be read from the mounted share on macOS, Guest Tools uses the download fallback. Diagnostics count file clipboard writes confirmed by the guest. — [@yxc0915](https://github.com/yxc0915)
- Show QEMU Metal precision notes as informational logs so they do not increase the unread error count. — [@yxc0915](https://github.com/yxc0915)
- Fix files added to the default shared folder not appearing or syncing slowly in the VM, and use the new location after moving a portable directory. Reinstall Guest Tools in the VM after upgrading. — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- Clean up orphaned suspend files and retry sealing or cleaning up state when Windows briefly holds the files open. Suspend and resume support VMs stored under long paths. Starting a VM with a recoverable state asks you to resume or discard it first. [#109](https://github.com/Nwflower/Reims-Go/pull/109) — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- Fix Npcap bridging when a physical adapter is bound to a Hyper-V external virtual switch by using its associated management adapter for host and guest traffic. — [@ssdsl0126](https://github.com/ssdsl0126)
- Fix Win → Command shortcuts opening the Windows Start menu during slow file sync or WebDAV mounting. — [@reiasu2](https://github.com/reiasu2)
- Fix name validation for temporary macOS VMs created by MCP and expose suspend and resume for authorized VMs. — [@Nwflower](https://github.com/Nwflower)
- Show which settings the active runtime does not support in the plugin list and settings dialog. — [@cosimawei](https://github.com/cosimawei)
- Fix saved plugin secrets remaining masked after being cleared and preserve save order when the same setting is edited repeatedly. — [@bvzrays](https://github.com/bvzrays)
- Keep the highlight on the current option of a segmented control after it was briefly disabled while saving. — [@Nwflower](https://github.com/Nwflower)
- Include Guest Tools and network log lines when a VM fails to start from the command line. — [@Nwflower](https://github.com/Nwflower)
- Fix deleted VMs leaving behind their directory on Windows due to transient file locks and breaking subsequent creation of a VM with the same name. Wait for the log monitor to exit and close bridge sockets before deletion, retry directory removal if the VM was already unregistered, and validate non-empty target directories upfront in the create wizard, CLI, and clone flows. Check whether another registered VM uses the directory before removing it. — [@icaruszezen](https://github.com/icaruszezen), [@Nwflower](https://github.com/Nwflower)
- Fixed missing settings such as the SSH port when a VM is identified by name only. Agent tools used to report that SSH port forwarding was off. — [@Nwflower](https://github.com/Nwflower)

### Removals

- Theme manifests no longer accept the `sounds` field, which never took effect. Themes with an interactive script can play their own sounds. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Guide new issues with missing details, possible duplicates, and where to submit them, and regularly diagnose the code to open improvement issues. — [@Nwflower](https://github.com/Nwflower)
- Use OpenCodeReview for PR reviews with isolated read-only repository analysis, incremental commit ranges, and non-blocking CI status. — [@Nwflower](https://github.com/Nwflower)
- Raise the token budget for automated PR reviews and publish completed results when some review tasks fail. — [@Nwflower](https://github.com/Nwflower)
- Require automated review findings to include a trigger, impact, and code evidence, and report coverage in the summary. — [@Nwflower](https://github.com/Nwflower)
- Automated PR reviews lead with the trigger and impact and omit code suggestions by default. — [@Nwflower](https://github.com/Nwflower)

## v0.2.12 — 2026-12-03

[中文](#cn-v0.2.12) | [English](#en-v0.2.12)

<h3 id="cn-v0.2.12">新增功能</h3>

- 新增默认启用的「虚拟机交互」扩展，统一处理虚拟机截图、鼠标、键盘与文本输入；新增按虚拟机授权的插件控制通道和 MCP 服务。 — [@bvzrays](https://github.com/bvzrays)
- 「帮助」菜单和「关于」页新增官方网站与使用文档入口，按界面语言打开 [reims.dev](https://reims.dev/) 的中文或英文页面。 — [@Nwflower](https://github.com/Nwflower)
- 可为每台虚拟机指定目标显示器。目标显示器断开时，窗口回退到主显示器（[#63](https://github.com/Nwflower/Reims-Go/pull/63)）。 — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- 支持将 Windows 文件、文件夹、图片及文本或网址直接拖入 macOS 虚拟机窗口，提供宿主机零拷贝 WebDAV 映射、桌面直投、照片原生导入与跨应用隐身模拟粘贴。 — [@YinLiaoCo](https://github.com/YinLiaoCo)
- 虚拟机可使用 Npcap 桥接到指定的有线或无线网卡，运行中可切换桥接出口。宿主与客体可经同一网卡双向访问，需要 Npcap 1.83 或更高版本。 [#54](https://github.com/Nwflower/Reims-Go/pull/54) — [@ssdsl0126](https://github.com/ssdsl0126)
- 已安装的 macOS 虚拟机可通过 Guest Tools 使用宿主系统 DNS 或 DoH，适用于直连 DNS 受限的网络。 [#65](https://github.com/Nwflower/Reims-Go/pull/65) — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- 在 macOS 虚拟机设置中选择跟随宿主机或固定时区。同步需要更新并授权 Guest Tools。 [#66](https://github.com/Nwflower/Reims-Go/pull/66) — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- 支持 VMX 的 Windows 宿主机可为单台 macOS 虚拟机启用嵌套虚拟化。默认关闭，冷启动后生效。 [#72](https://github.com/Nwflower/Reims-Go/pull/72) — [@zhongruan0522](https://github.com/zhongruan0522), [@yxc0915](https://github.com/yxc0915)
- 虚拟机修饰键设置新增「聚焦时拦截宿主机快捷键」开关，聚焦虚拟机窗口时拦截 Windows 的 Win 与 Alt 快捷键并自动置顶低级键盘钩子。 [#73](https://github.com/Nwflower/Reims-Go/pull/73) — [@reiasu2](https://github.com/reiasu2)

### 体验优化

- 具有相同挂起兼容标识的 Alpha 修订可恢复同一主编号下保存的虚拟机挂起状态。 — [@yxc0915](https://github.com/yxc0915)

### 问题修复

- 开启无边框模式时若 `reims-ctl show` 未输出分辨率，改为从 `vm.toml` 回读已配置的 `[display].resolution`，避免界面误显示默认 `1920x1080`。 — [@YinLiaoCo](https://github.com/YinLiaoCo)
- 保护在册 CoW 副本依赖的父磁盘，删除最后一个副本后可恢复启动和磁盘修改，历史残留文件不再阻断操作。 — [@Admilkk](https://github.com/Admilkk)
- 修复 Windows 宿主机与 macOS 虚拟机之间的剪贴板同步失效问题，包括重复复制和挂起恢复后的失效。减少大图同步的重复读取和拷贝。请在虚拟机内重新安装 Guest Tools 以升级到 `v14`。 — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- 修复插件市场平台与引擎兼容校验不一致、外部主题在重启或升级后丢失、安全模式或 CLI 停用无关插件误清空当前主题，以及隐藏对话框阻断快捷键和审批弹窗在小窗口被裁切的问题。 [#93](https://github.com/Nwflower/Reims-Go/issues/93) — [@Dnyo666](https://github.com/Dnyo666)
- 修复多台桥接虚拟机同时启停时的偶发断网，以及停用 Npcap 插件后桥接通道被后台任务重新打开的问题。 — [@ssdsl0126](https://github.com/ssdsl0126)
- 修复 Npcap 桥接时宿主与虚拟机无法通过同一物理网卡的局域网地址双向访问的问题，支持有线、WLAN、IPv4 与 IPv6，需要 Npcap 1.83 或更高版本。 — [@ssdsl0126](https://github.com/ssdsl0126)
- 修复网络应用失败回滚后出口选中项与实际配置不一致的问题，补齐备用启动路径的桥接参数归属，并在网络操作结束后回收无使用者的虚拟机网络锁。 — [@ssdsl0126](https://github.com/ssdsl0126)
- Windows 内存检查计入分页文件可增长的空间，避免明明能启动的虚拟机因当前提交内存上限而被拦截。 — [@Nwflower](https://github.com/Nwflower)
- 重新导入同版本运行时失败时保留旧运行时，避免被占用的 Windows 文件导致已安装的运行时缺失。 — [@Admilkk](https://github.com/Admilkk)
- 在支持固定显示模式的运行时中，创建和设置虚拟机时可在窗口模式选择目标显示器的原生分辨率，并缩放以适应窗口。 — [@cxykhaos](https://github.com/cxykhaos)
- Windows 显卡检测仅保留当前在位且正常启动的显示适配器，避免已拔出或已禁用的显卡继续出现在可用显卡列表中。 — [@icaruszezen](https://github.com/icaruszezen)

### 安全

- 为 `ui:script` 交互主题补齐脚本 SHA-256 哈希锚定与高危审批详情（从 `v0.2.11` 升级后已启用的 `ui:script` 主题首次启动需重新确认一次），并为插件市场下载加固直连防 HTTPS 降级、体积硬上限、慢流超时、版本路径校验及陈旧缓存信任降级一致性。 [#93](https://github.com/Nwflower/Reims-Go/issues/93) — [@Dnyo666](https://github.com/Dnyo666)
- 禁止恢复旧版 TCP 桥接及管理通道，防止客体经 SLIRP 冒用 QEMU 连接；正常关机后重新启动即可迁移到 Unix 通道，旧挂起状态需确认放弃后再冷启动。 — [@ssdsl0126](https://github.com/ssdsl0126)

### 其他变更

- 新增本地定向、CI 与发布三档测试，并用真实 WebView2 首启冒烟验证客户端数据目录设置。 — [@Nwflower](https://github.com/Nwflower)
- 每天北京时间 0 点以 `main` 上最新的 `fix` 提交自动发布 Alpha 测试版，该提交已发布时跳过。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.12">New Features</h3>

- Add the enabled-by-default Computer Use extension for VM screenshots, pointer, keyboard, and text input, plus per-VM authorization and the MCP service. — [@bvzrays](https://github.com/bvzrays)
- Open the official website and documentation from the Help menu and the About page, in Chinese or English to match the app language. See [reims.dev](https://reims.dev/en). — [@Nwflower](https://github.com/Nwflower)
- Choose a target monitor per VM. The window falls back to the primary monitor if the target is disconnected ([#63](https://github.com/Nwflower/Reims-Go/pull/63)). — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- Support dragging Windows files, folders, images, and text or URLs directly into the macOS VM window with zero-copy host WebDAV shares, direct Desktop placement, native Photos import, and stealth cross-app paste. — [@YinLiaoCo](https://github.com/YinLiaoCo)
- Bridge a VM to a selected Ethernet or Wi-Fi adapter with Npcap and switch uplinks while the VM is running. Bidirectional host and guest access on the same adapter requires Npcap 1.83 or later. [#54](https://github.com/Nwflower/Reims-Go/pull/54) — [@ssdsl0126](https://github.com/ssdsl0126)
- Use the host DNS resolver or DoH through Guest Tools in installed macOS VMs on networks that block direct DNS. [#65](https://github.com/Nwflower/Reims-Go/pull/65) — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- Set a fixed timezone or follow the host in macOS VM settings. Sync requires updated and authorized Guest Tools. [#66](https://github.com/Nwflower/Reims-Go/pull/66) — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- Enable nested virtualization per macOS VM on Windows hosts with WHPX VMX support. Off by default, applied on cold start. [#72](https://github.com/Nwflower/Reims-Go/pull/72) — [@zhongruan0522](https://github.com/zhongruan0522), [@yxc0915](https://github.com/yxc0915)
- Add a per-VM "Capture Host Shortcuts" toggle under modifier key settings to block Windows Win/Alt shortcuts and promote the low-level keyboard hook while the VM window is focused. [#73](https://github.com/Nwflower/Reims-Go/pull/73) — [@reiasu2](https://github.com/reiasu2)

### Improvements

- Alpha revisions with the same suspend compatibility ID can resume VM state saved under the same base version. — [@yxc0915](https://github.com/yxc0915)

### Bug Fixes

- Read `[display].resolution` from `vm.toml` when `reims-ctl show` omits the resolution in borderless mode so the UI no longer falls back to `1920x1080`. — [@YinLiaoCo](https://github.com/YinLiaoCo)
- Protect backing disks used by registered CoW clones, and allow startup and disk changes once the last dependent VM is deleted even if older overlay files remain. — [@Admilkk](https://github.com/Admilkk)
- Fix clipboard sync between a Windows host and a macOS VM, including failures after copying the same content again or resuming a suspended VM. Reduce repeated reads and copies when syncing large images. Reinstall Guest Tools inside the VM to upgrade to `v14`. — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- Fix mismatched plugin market platform and engine compatibility checks, external theme loss across restarts and upgrades, unrelated safe-mode or CLI disables clearing the active theme, hidden dialogs blocking shortcuts, and approval modal list clipping on compact windows. [#93](https://github.com/Nwflower/Reims-Go/issues/93) — [@Dnyo666](https://github.com/Dnyo666)
- Fix intermittent network loss when bridged VMs start and stop concurrently, and prevent background tasks from reopening bridge channels after the Npcap plugin is disabled. — [@ssdsl0126](https://github.com/ssdsl0126)
- Fix bidirectional LAN access between the host and bridged VMs through the same physical adapter, supporting Ethernet, WLAN, IPv4, and IPv6 with Npcap 1.83 or later. — [@ssdsl0126](https://github.com/ssdsl0126)
- Keep the selected network mode and uplink aligned with the actual configuration after a failed apply, track bridge argument ownership in fallback startup, and reclaim unused per-VM network locks. — [@ssdsl0126](https://github.com/ssdsl0126)
- Windows memory checks account for available page-file growth so the current commit limit does not block VMs that can start. — [@Nwflower](https://github.com/Nwflower)
- Preserve the existing runtime when reimporting the same version fails, including when Windows has files open. — [@Admilkk](https://github.com/Admilkk)
- Allow the target display’s native resolution in windowed mode when creating or configuring a VM with a fixed-display-mode runtime, scaling it to fit the window. — [@cxykhaos](https://github.com/cxykhaos)
- Detect only present, started display adapters on Windows so unplugged or disabled GPUs no longer appear in the available GPU list. — [@icaruszezen](https://github.com/icaruszezen)

### Security

- Enforce script SHA-256 hash pinning and full high-risk approval disclosure for `ui:script` interactive themes (existing `v0.2.11` `ui:script` themes require one-time re-approval on first startup), and harden plugin market downloads with direct HTTPS-only redirects, hard size caps, stall timeouts, version path validation, and stale-cache trust parity. [#93](https://github.com/Nwflower/Reims-Go/issues/93) — [@Dnyo666](https://github.com/Dnyo666)
- Reject legacy TCP bridge and management channels to prevent guests from impersonating QEMU through SLIRP. A normal shutdown and restart migrates to Unix channels; suspended legacy VMs require confirmation to discard their suspended state before a cold start. — [@ssdsl0126](https://github.com/ssdsl0126)

### Chores

- Add focused, CI, and release test profiles, including a first-launch WebView2 smoke test that checks client data-folder setup. — [@Nwflower](https://github.com/Nwflower)
- Publish an alpha build every day at midnight Beijing time from the newest `fix` commit on `main`, skipping commits that were already released. — [@Nwflower](https://github.com/Nwflower)

## v0.2.11 — 2026-12-01

[中文](#cn-v0.2.11) | [English](#en-v0.2.11)

<h3 id="cn-v0.2.11">新增功能</h3>

- Intel 虚拟机可在运行中挂起并保存内存和图形状态，下次启动时恢复会话。保存失败时回滚。请在「内核」页启用 Alpha，并选用支持 `vm-suspend` 的运行时，例如 [`c953356` Alpha](https://github.com/yxc0915/reims-vgpu/releases/tag/runtime-c953356)（[#37](https://github.com/Nwflower/Reims-Go/pull/37)）。 — [@yxc0915](https://github.com/yxc0915)
- Guest Tools v8 支持按虚拟机添加和管理宿主机共享文件夹，并检查所选卷（[#39](https://github.com/Nwflower/Reims-Go/pull/39)）。 — [@reiasu2](https://github.com/reiasu2)
- 离线安装包和镜像可由内置下载器并行分片下载，插件也可通过 `downloaders` 提供下载器（[#24](https://github.com/Nwflower/Reims-Go/pull/24)、[#52](https://github.com/Nwflower/Reims-Go/pull/52)）。 — [@Admilkk](https://github.com/Admilkk), [@yfl520](https://github.com/yfl520)
- 「镜像」页取代「安装包」页，可在内置 macOS 镜像源和通过 `images.source` 注册的插件镜像源之间切换。 — [@Nwflower](https://github.com/Nwflower)
- 发布插件 UI 契约 `uiApi 2.0` 和桥接契约 `bridgeApi 1.0`。主题可添加插槽和全窗装饰层，调整布局，并覆盖图标和品牌标志。 — [@Nwflower](https://github.com/Nwflower)
- 可按虚拟机重映射 Windows 修饰键，包括将 Win 键映射为 macOS Command（[#53](https://github.com/Nwflower/Reims-Go/pull/53)）。 — [@reiasu2](https://github.com/reiasu2)
- 可轮换 OpenCore SMBIOS 硬件标识，也可选择让客体的 SMBIOS Type 17 内存规格跟随宿主机（[#47](https://github.com/Nwflower/Reims-Go/pull/47)、[#44](https://github.com/Nwflower/Reims-Go/pull/44)）。 — [@yfl520](https://github.com/yfl520)
- 虚拟机存储设置支持启用 `qcow2` 扩展 L2 子簇（`extended_l2`），并提供 Windows Defender 排除项配置引导（[#56](https://github.com/Nwflower/Reims-Go/pull/56)）。 — [@reiasu2](https://github.com/reiasu2)
- 虚拟机可选择关机方式并一键强制退出（[#51](https://github.com/Nwflower/Reims-Go/pull/51)）。 — [@ELDment](https://github.com/ELDment)
- 关闭虚拟机窗口时可在确认框中选择关机，支持挂起的虚拟机也可选择挂起。 — [@yxc0915](https://github.com/yxc0915)
- 「关于」页新增 Discord 社区入口（[#57](https://github.com/Nwflower/Reims-Go/pull/57)）。 — [@Dnyo666](https://github.com/Dnyo666)
- 可在「插件」页停用内置 macOS 客体插件，虚拟机生命周期操作由其所属驱动处理。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 全屏切换保留客体分辨率，因此可在全屏下使用 1.5× HiDPI（[#22](https://github.com/Nwflower/Reims-Go/pull/22)）。 — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- 插件列表、市场和首启向导统一图标、信任标记、筛选和搜索样式，并补齐语言包图标及从右到左的布局。 — [@Nwflower](https://github.com/Nwflower)
- 「镜像」页加载时显示品牌动画，并提示镜像服务的可用性。 — [@Nwflower](https://github.com/Nwflower)
- 启动时迁移旧数据目录。遇到由更新版本写入或版本记录损坏的目录时，客户端以只读方式打开。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复 Apple 在线恢复镜像的下载鉴权和分区 chunklist 校验。 — [@Nwflower](https://github.com/Nwflower), [@yfl520](https://github.com/yfl520)
- 修复离线安装路径中的主目录展开（[#34](https://github.com/Nwflower/Reims-Go/pull/34)）。 — [@yxc0915](https://github.com/yxc0915)
- 修复 Windows 剪贴板占用时的同步失败，以及 DIB 和 PNG 转换导致的剪贴板回声（[#28](https://github.com/Nwflower/Reims-Go/pull/28)）。 — [@reiasu2](https://github.com/reiasu2)
- 修复 Guest Tools 回退文件同步中的删除传播（[#33](https://github.com/Nwflower/Reims-Go/pull/33)）。 — [@yxc0915](https://github.com/yxc0915)
- 修复 Guest Tools 挂载 Windows 驱动器时的认证。CLI 直接启动虚拟机时保留 Guest Tools。 — [@yxc0915](https://github.com/yxc0915), [@Nwflower](https://github.com/Nwflower)
- 清理失效的显卡驱动缓存，从正在使用的显示驱动包中查找缺失的 Vulkan ICD，并在向导与 `reims-go doctor` 中显示探测结果（[#21](https://github.com/Nwflower/Reims-Go/pull/21)、[#46](https://github.com/Nwflower/Reims-Go/pull/46)）。 — [@reiasu2](https://github.com/reiasu2), [@ChenRuoT](https://github.com/ChenRuoT)
- 降低软件合成模式下的弹窗卡顿（[#57](https://github.com/Nwflower/Reims-Go/pull/57)）。 — [@Dnyo666](https://github.com/Dnyo666)
- 正确报告虚拟机列表读取错误及插件状态，并允许在虚拟机挂起后停用其驱动插件。 — [@Nwflower](https://github.com/Nwflower)

### 安全

- WebDAV 和回退文件同步共用目录边界检查，限制在获准的共享目录内读写（[#38](https://github.com/Nwflower/Reims-Go/pull/38)）。 — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- 阻止会影响现有内部快照的磁盘改写（[#56](https://github.com/Nwflower/Reims-Go/pull/56)）。 — [@reiasu2](https://github.com/reiasu2)

### 其他变更

- 客户端从 Reims vGPU fork 的目录读取正式版和预览版运行时。 — [@yxc0915](https://github.com/yxc0915)
- 前端和脚本的静态检查会拒绝空的异常处理代码。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.11">New Features</h3>

- Suspend a running Intel VM with its memory and graphics state, then resume the session on the next start. Failed saves roll back. Enable Alpha on the Kernel page and select a runtime that supports `vm-suspend`, such as [`c953356` Alpha](https://github.com/yxc0915/reims-vgpu/releases/tag/runtime-c953356) ([#37](https://github.com/Nwflower/Reims-Go/pull/37)). — [@yxc0915](https://github.com/yxc0915)
- Guest Tools v8 lets you add and manage host folders per VM and validates the selected volume ([#39](https://github.com/Nwflower/Reims-Go/pull/39)). — [@reiasu2](https://github.com/reiasu2)
- The built-in downloader fetches offline installers and images in parallel chunks, and plugins can provide downloaders through `downloaders` ([#24](https://github.com/Nwflower/Reims-Go/pull/24), [#52](https://github.com/Nwflower/Reims-Go/pull/52)). — [@Admilkk](https://github.com/Admilkk), [@yfl520](https://github.com/yfl520)
- Images replaces Installers and lets you switch between the built-in macOS source and plugin sources registered through `images.source`. — [@Nwflower](https://github.com/Nwflower)
- Publish the `uiApi 2.0` and `bridgeApi 1.0` plugin contracts. Themes can add slots and full-window layers, adjust layout, and override icons and branding. — [@Nwflower](https://github.com/Nwflower)
- Remap Windows modifier keys per VM, including mapping the Windows key to macOS Command ([#53](https://github.com/Nwflower/Reims-Go/pull/53)). — [@reiasu2](https://github.com/reiasu2)
- Rotate OpenCore SMBIOS identifiers or opt to match the guest's SMBIOS Type 17 memory information to the host ([#47](https://github.com/Nwflower/Reims-Go/pull/47), [#44](https://github.com/Nwflower/Reims-Go/pull/44)). — [@yfl520](https://github.com/yfl520)
- VM storage settings can enable `qcow2` extended L2 subclusters (`extended_l2`) and guide you through Windows Defender exclusions ([#56](https://github.com/Nwflower/Reims-Go/pull/56)). — [@reiasu2](https://github.com/reiasu2)
- Choose how to shut down a VM or force it to exit in one click ([#51](https://github.com/Nwflower/Reims-Go/pull/51)). — [@ELDment](https://github.com/ELDment)
- Confirm shutdown when closing a VM window, with a suspend option for supported VMs. — [@yxc0915](https://github.com/yxc0915)
- Find the Discord community in About ([#57](https://github.com/Nwflower/Reims-Go/pull/57)). — [@Dnyo666](https://github.com/Dnyo666)
- Disable the built-in macOS guest plugin from Plugins. Each VM's owning driver handles its lifecycle actions. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Switching to fullscreen preserves the guest resolution, allowing 1.5× HiDPI in fullscreen ([#22](https://github.com/Nwflower/Reims-Go/pull/22)). — [@reiasu2](https://github.com/reiasu2), [@Nwflower](https://github.com/Nwflower)
- Plugins, Marketplace, and first-run setup share their icons, trust badges, filters, and search controls, with language-pack icons and right-to-left layouts. — [@Nwflower](https://github.com/Nwflower)
- Images shows a loading animation and reports whether the image service is available. — [@Nwflower](https://github.com/Nwflower)
- Upgrade older data folders on startup. The client opens folders written by a newer version or with a damaged version record in read-only mode. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Fix Apple recovery download authentication and partition chunklist validation. — [@Nwflower](https://github.com/Nwflower), [@yfl520](https://github.com/yfl520)
- Fix home-directory expansion in offline installer paths ([#34](https://github.com/Nwflower/Reims-Go/pull/34)). — [@yxc0915](https://github.com/yxc0915)
- Fix sync failures when the Windows clipboard is busy and prevent clipboard echo during DIB and PNG conversion ([#28](https://github.com/Nwflower/Reims-Go/pull/28)). — [@reiasu2](https://github.com/reiasu2)
- Fix deletion propagation in Guest Tools fallback sync ([#33](https://github.com/Nwflower/Reims-Go/pull/33)). — [@yxc0915](https://github.com/yxc0915)
- Fix authentication for Windows drives mounted through Guest Tools. Direct CLI starts retain Guest Tools. — [@yxc0915](https://github.com/yxc0915), [@Nwflower](https://github.com/Nwflower)
- Clear stale GPU driver cache entries, find missing Vulkan ICDs in active display driver packages, and show the results in setup and `reims-go doctor` ([#21](https://github.com/Nwflower/Reims-Go/pull/21), [#46](https://github.com/Nwflower/Reims-Go/pull/46)). — [@reiasu2](https://github.com/reiasu2), [@ChenRuoT](https://github.com/ChenRuoT)
- Reduce dialog stutter in software rendering ([#57](https://github.com/Nwflower/Reims-Go/pull/57)). — [@Dnyo666](https://github.com/Dnyo666)
- Report VM inventory failures and plugin state accurately. A driver can be disabled once its VMs are suspended. — [@Nwflower](https://github.com/Nwflower)

### Security

- WebDAV and fallback file sync share path checks that limit reads and writes to authorized folders ([#38](https://github.com/Nwflower/Reims-Go/pull/38)). — [@reiasu2](https://github.com/reiasu2), [@yxc0915](https://github.com/yxc0915)
- Block disk rewrites that would affect existing internal snapshots ([#56](https://github.com/Nwflower/Reims-Go/pull/56)). — [@reiasu2](https://github.com/reiasu2)

### Chores

- The client lists stable and preview runtimes from the Reims vGPU fork's catalog. — [@yxc0915](https://github.com/yxc0915)
- Static checks reject empty exception handlers in the frontend and scripts. — [@Nwflower](https://github.com/Nwflower)

## v0.2.10 — 2026-11-30

[中文](#cn-v0.2.10) | [English](#en-v0.2.10)

<h3 id="cn-v0.2.10">新增功能</h3>

- 新增 `reims-go plugin pack` 命令。打包时执行静态检查，生成 `SHA256SUMS`，并可签名生成 `SHA256SUMS.sig`。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 插件市场默认读取 `reims-go/plugins` 组织仓库，主源不可用时自动回退到 jsDelivr。 — [@Nwflower](https://github.com/Nwflower)
- 调整繁体中文（`zh-TW`）在语言列表中的名称。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复虚拟机中物理键盘输入偶发重复或错序，以及中文拼音首字母重复。已安装 `runtime-3731afd-p3` 的用户可直接升级客户端（[#14](https://github.com/Nwflower/Reims-Go/issues/14)）。 — [@Nwflower](https://github.com/Nwflower)
- 修复切换标题栏菜单时的闪烁和浮层焦点提示冲突（[#16](https://github.com/Nwflower/Reims-Go/pull/16)）。 — [@Dnyo666](https://github.com/Dnyo666)

### 安全

- 插件签名可通过客户端内置的 Ed25519 可信公钥环验证。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.10">New Features</h3>

- Add `reims-go plugin pack` to scan a plugin, build its package, write `SHA256SUMS`, and optionally sign it as `SHA256SUMS.sig`. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- The marketplace defaults to the `reims-go/plugins` organization repository and falls back to jsDelivr when the primary source is unavailable. — [@Nwflower](https://github.com/Nwflower)
- Update the display name for Traditional Chinese (`zh-TW`) in the language list. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Fix occasional repeated or reordered physical keystrokes and duplicated initial Pinyin letters in VMs. Users with `runtime-3731afd-p3` can upgrade the client directly ([#14](https://github.com/Nwflower/Reims-Go/issues/14)). — [@Nwflower](https://github.com/Nwflower)
- Fix flicker and competing focus indicators when switching title bar menus ([#16](https://github.com/Nwflower/Reims-Go/pull/16)). — [@Dnyo666](https://github.com/Dnyo666)

### Security

- Verify plugin signatures against the client's built-in trusted Ed25519 keyring. — [@Nwflower](https://github.com/Nwflower)

## v0.2.9 — 2026-11-30

[中文](#cn-v0.2.9) | [English](#en-v0.2.9)

<h3 id="cn-v0.2.9">新增功能</h3>

- 本地化 v2 支持区域回退、ICU 复数与格式化以及第三方语言包。新增 `reims-go plugin locale init|check`，并本地化系统托盘、文件选择器和安装引导（[#10](https://github.com/Nwflower/Reims-Go/pull/10)）。 — [@Dnyo666](https://github.com/Dnyo666)
- 「关于」页可在 `stable`、`alpha` 和 `dev` 更新通道之间切换。安装测试版时保留上一版本，以便回退。 — [@Nwflower](https://github.com/Nwflower)
- 「插件」页新增单独的市场标签页。CLI 新增 `reims-go plugin search`、`update` 和 `install`。 — [@Nwflower](https://github.com/Nwflower)
- 「内核」页和 CLI 可删除未激活的旧运行时，释放磁盘空间。 — [@Nwflower](https://github.com/Nwflower)
- CoW 派生链达到两层或父镜像缺失时，`reims-go doctor`、宿主体检及虚拟机存储设置会提示排查。 — [@Nwflower](https://github.com/Nwflower)
- 「关于」页可查看随应用提供的第三方开源许可证。 — [@Nwflower](https://github.com/Nwflower)
- FileVault 预启动界面支持鼠标和数字键盘输入（[#6](https://github.com/Nwflower/Reims-Go/pull/6)）。 — [@yxc0915](https://github.com/yxc0915)

### 体验优化

- 插件市场按需加载并缓存索引，提供内置离线索引，也可通过 `REIMS_GO_PLUGIN_MARKET_URL` 指定镜像或关闭远程市场。 — [@Nwflower](https://github.com/Nwflower)
- 回收空间与创建 CoW 派生盘时保留源 `qcow2` 的建盘参数。导入时使用统一的建盘默认值。 — [@Nwflower](https://github.com/Nwflower)
- 应用错误带有错误码和脱敏诊断详情。改进窄窗口布局和文字对比度。 — [@Dnyo666](https://github.com/Dnyo666), [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复新建虚拟机向导和「安装包」页的下载进度不同步（[#13](https://github.com/Nwflower/Reims-Go/pull/13)）。 — [@icaruszezen](https://github.com/icaruszezen)
- 重启虚拟机前等待 QEMU 退出并回收已提交内存，避免连续重启时内存叠加或启动失败。 — [@Nwflower](https://github.com/Nwflower)

### 安全

- 插件导入与已安装插件页可查看静态扫描报告，`reims-go plugin doctor` 支持扫描 ZIP 并输出 JSON。扫描会拦截未获准的二进制或脚本、SVG 主动内容和越过宿主边界的代码。 — [@Nwflower](https://github.com/Nwflower)
- L3 Sidecar 安装提示说明原生程序使用当前 Windows 用户权限，并显示可执行文件的 SHA-256。 — [@Nwflower](https://github.com/Nwflower)
- 市场在下载前检查插件兼容性和撤回状态，下载后核验 SHA-256。 — [@Nwflower](https://github.com/Nwflower)

### 移除

- 移除 GitCode 运行时镜像下载源和镜像同步。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 新增系统盘小文件 I/O 基准。工具覆盖 macOS 客体计时、QMP 块层采样和与显示语言无关的 Windows 磁盘计数器。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.9">New Features</h3>

- Localization v2 supports regional fallback, ICU plurals and formatting, and third-party language packs. Add `reims-go plugin locale init|check` and localize the system tray, file pickers, and installation guide ([#10](https://github.com/Nwflower/Reims-Go/pull/10)). — [@Dnyo666](https://github.com/Dnyo666)
- Switch between `stable`, `alpha`, and `dev` updates in About. Installing an alpha keeps a backup of the previous version for rollback. — [@Nwflower](https://github.com/Nwflower)
- Plugins gains a dedicated Marketplace tab. The CLI adds `reims-go plugin search`, `update`, and `install`. — [@Nwflower](https://github.com/Nwflower)
- Free disk space by removing inactive runtimes from the Kernel page or the CLI. — [@Nwflower](https://github.com/Nwflower)
- `reims-go doctor`, host diagnostics, and VM storage settings warn when a CoW chain is at least two layers deep or a backing image is missing. — [@Nwflower](https://github.com/Nwflower)
- Read bundled third-party open-source licenses in About. — [@Nwflower](https://github.com/Nwflower)
- Use mouse and numeric keypad input on the FileVault preboot screen ([#6](https://github.com/Nwflower/Reims-Go/pull/6)). — [@yxc0915](https://github.com/yxc0915)

### Improvements

- The marketplace loads and caches its index on demand and ships an offline fallback. Set `REIMS_GO_PLUGIN_MARKET_URL` to use a mirror or disable the remote marketplace. — [@Nwflower](https://github.com/Nwflower)
- Disk compaction and CoW cloning preserve the source `qcow2` creation options. Imports use consistent creation defaults. — [@Nwflower](https://github.com/Nwflower)
- App errors include codes and redacted diagnostic details. Narrow layouts and text contrast are improved. — [@Dnyo666](https://github.com/Dnyo666), [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Synchronize installer download progress between the VM creation wizard and Installers ([#13](https://github.com/Nwflower/Reims-Go/pull/13)). — [@icaruszezen](https://github.com/icaruszezen)
- Wait for QEMU to exit and release committed memory before restarting a VM, preventing memory buildup and launch failures during repeated restarts. — [@Nwflower](https://github.com/Nwflower)

### Security

- Show scan reports before importing plugins and on the installed plugins page. `reims-go plugin doctor` scans ZIP files and can emit JSON. Scans block unauthorized binaries or scripts, active SVG content, and code that crosses host boundaries. — [@Nwflower](https://github.com/Nwflower)
- L3 Sidecar prompts explain that native programs run with the current Windows user's permissions and show the executable's SHA-256. — [@Nwflower](https://github.com/Nwflower)
- The marketplace checks compatibility and withdrawal status before download, then verifies the downloaded file's SHA-256. — [@Nwflower](https://github.com/Nwflower)

### Removals

- Remove the GitCode runtime download mirror and its sync job. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Add a system-disk small-file I/O benchmark with macOS guest timing, QMP block statistics, and language-independent Windows disk counters. — [@Nwflower](https://github.com/Nwflower)

## v0.2.8 — 2026-11-29

[中文](#cn-v0.2.8) | [English](#en-v0.2.8)

<h3 id="cn-v0.2.8">新增功能</h3>

- 客户端和 `reims-go doctor` 检查 Vulkan 1.3、PCI ID 和所需扩展，并提示有黑屏或设备丢失风险的显卡，包括 AMD Vega、Polaris 和 RX 6600 XT。向导与设置页可切换到 VMware SVGA（[#4](https://github.com/Nwflower/Reims-Go/issues/4)）。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 新建虚拟机默认使用自动显卡选择，减少驱动更新后原驱动路径失效的情况。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 内置解压 `.tar.zst`，修复 Windows 10 22H2 等系统因自带 `tar.exe` 缺少 zstd 解压器而无法下载或导入运行时（[#5](https://github.com/Nwflower/Reims-Go/issues/5)）。 — [@Nwflower](https://github.com/Nwflower)
- 正确识别 AMD Radeon 核显和 Intel Core Ultra 集成 Arc，并跳过失效的 Vulkan ICD 注册表路径。 — [@Nwflower](https://github.com/Nwflower)
- 启动前检查 WHPX，避免将未启用虚拟化误报为磁盘空间不足。排障包也会记录 Vulkan 门槛拒绝和 `ERROR_DEVICE_LOST`。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.8">New Features</h3>

- The client and `reims-go doctor` check for Vulkan 1.3, identify GPUs by PCI ID, and check required extensions. They flag black-screen or device-loss risks on hardware such as AMD Vega, Polaris, and RX 6600 XT. Setup and settings offer VMware SVGA as an alternative ([#4](https://github.com/Nwflower/Reims-Go/issues/4)). — [@Nwflower](https://github.com/Nwflower)

### Improvements

- New VMs default to automatic GPU selection, avoiding a stale driver path after a graphics driver update. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Extract `.tar.zst` in the client so Windows 10 22H2 and other systems whose `tar.exe` lacks zstd support can download or import runtimes ([#5](https://github.com/Nwflower/Reims-Go/issues/5)). — [@Nwflower](https://github.com/Nwflower)
- Recognize AMD Radeon integrated graphics and Intel Core Ultra integrated Arc, and ignore stale Vulkan ICD registry paths. — [@Nwflower](https://github.com/Nwflower)
- Check WHPX before starting a VM so disabled virtualization is reported as such. Diagnostic bundles also record Vulkan requirement failures and `ERROR_DEVICE_LOST`. — [@Nwflower](https://github.com/Nwflower)

## v0.2.7 — 2026-11-29

[中文](#cn-v0.2.7) | [English](#en-v0.2.7)

<h3 id="cn-v0.2.7">新增功能</h3>

- 新增「插件」页和 `reims-go plugin` 命令，可管理内置扩展、导入本地插件包、热重载开发目录和通过 `--safe-mode` 恢复。 — [@Nwflower](https://github.com/Nwflower)
- 「虚拟机窗口安装引导」插件在虚拟机窗口旁提供离线安装、在线恢复和内置恢复步骤，支持输入命令、退出恢复后重启续接及折叠。停用后仍可从主窗口进入恢复卡片（[#3](https://github.com/Nwflower/Reims-Go/pull/3)）。 — [@yxc0915](https://github.com/yxc0915)
- 新增「关于」页和应用内更新。正式版更新可续传，通过 `SHA256SUMS.txt` 校验后可替换程序并重启。保留原发布文件名时，更新会使用新版本的文件名。 — [@Nwflower](https://github.com/Nwflower)
- 主题插件支持热重载、配色编辑与 UI 契约校验，语言也可通过插件扩展。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 首次启动跟随系统语言，配置校验和 CLI 错误提示也支持本地化。 — [@Nwflower](https://github.com/Nwflower)
- 核心的 WHPX 降级和 Windows 10 冷重启选项继续可用。Guest Tools 传输、剪贴板互通、宿主输入和窗口安装引导可独立停用，相关监听与钩子随之停止。 — [@Nwflower](https://github.com/Nwflower)
- 标题栏菜单新增交流群入口。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复 Windows 回调泄漏。WebView2 界面健康检查可在崩溃后提示恢复。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 新增英文 README。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.7">New Features</h3>

- Add Plugins and the `reims-go plugin` CLI for enabling built-in extensions, importing local packages, hot-reloading development directories, and recovering with `--safe-mode`. — [@Nwflower](https://github.com/Nwflower)
- The VM Window Installation Guide plugin shows offline, online, and built-in recovery steps beside the VM. It can enter commands, continue after restarting out of recovery, and collapse. Disabling it leaves the recovery card in the main window ([#3](https://github.com/Nwflower/Reims-Go/pull/3)). — [@yxc0915](https://github.com/yxc0915)
- Add About and in-app stable updates. Downloads can resume and are checked against `SHA256SUMS.txt` before the app is replaced and restarted. Copies that keep the original release filename adopt the new release filename. — [@Nwflower](https://github.com/Nwflower)
- Theme plugins support hot reload, color scheme editing, and UI contract checks. Plugins can also add languages. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- First launch follows the system language. Configuration validation and CLI errors can also be localized. — [@Nwflower](https://github.com/Nwflower)
- The core retains WHPX fallback and Windows 10 cold-restart options. Disabling any of Guest Tools transport, clipboard sharing, host input, or the window guide stops its listeners and hooks. — [@Nwflower](https://github.com/Nwflower)
- The title bar menu links to the community chat. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Fix Windows callback leaks and add WebView2 health checks with a recovery prompt after a crash. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Add an English README. — [@Nwflower](https://github.com/Nwflower)

## v0.2.6 — 2026-11-29

[中文](#cn-v0.2.6) | [English](#en-v0.2.6)

<h3 id="cn-v0.2.6">新增功能</h3>

- 可按虚拟机设置 CPU 亲和性，支持自动、全部核心、性能核、避开低功耗核和自定义。运行中修改立即生效。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟机停机后可创建、回滚和删除恢复点。 — [@Nwflower](https://github.com/Nwflower)
- SSH 快捷操作可记住用户名、打开终端、写入 `~/.ssh/config` 或用 VS Code 远程连接。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟机运行时可将其窗口带到前台，或把全分辨率截图复制到剪贴板。 — [@Nwflower](https://github.com/Nwflower)
- 将文件拖进客户端可发送到虚拟机的共享文件夹。 — [@Nwflower](https://github.com/Nwflower)
- 可直接在页面标题处设置虚拟机的显示名。 — [@Nwflower](https://github.com/Nwflower)
- 新增标题栏菜单、虚拟机侧栏右键菜单以及 `Ctrl+B` 侧栏折叠快捷键。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 虚拟机页按运行状态突出主要操作，在摘要区显示负载、磁盘和 Guest Tools 状态。宽窗口下，预览与配置并排显示。 — [@Nwflower](https://github.com/Nwflower)
- 托盘为每台虚拟机提供子菜单和状态圆点，跟随 Windows 明暗主题，并在截图或后台任务出错时显示通知。 — [@Nwflower](https://github.com/Nwflower)
- 侧栏和空白预览使用对应 macOS 版本图标。安装包按大版本分组并折叠旧版本，加载失败时可重试。 — [@Nwflower](https://github.com/Nwflower)
- 降低 4K 预览的内存开销，及时释放删除虚拟机留下的后台资源和长时间运行产生的过期任务。 — [@Nwflower](https://github.com/Nwflower)
- 页面和弹窗按需加载，减少界面刷新与图形开销。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修复空间分布统计，让虚拟机文件和数据目录中的其他文件都计入用量。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 客户端许可证从 MIT 改为 Apache-2.0，发布同时提供独立 EXE 和 ZIP。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.6">New Features</h3>

- Set CPU affinity per VM to automatic, all cores, performance cores, avoid low-power cores, or a custom selection. Changes take effect while the VM is running. — [@Nwflower](https://github.com/Nwflower)
- Create, restore, and delete restore points while the VM is stopped. — [@Nwflower](https://github.com/Nwflower)
- SSH shortcuts remember the username, open a terminal, write to `~/.ssh/config`, or connect through VS Code. — [@Nwflower](https://github.com/Nwflower)
- Bring a running VM's window forward or copy a full-resolution screenshot to the clipboard. — [@Nwflower](https://github.com/Nwflower)
- Drop files into the client to send them to the VM's shared folder. — [@Nwflower](https://github.com/Nwflower)
- Set a VM's display name directly from its page title. — [@Nwflower](https://github.com/Nwflower)
- Add title bar menus, sidebar VM context menus, and the `Ctrl+B` sidebar shortcut. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- The VM page prioritizes actions for the current state and summarizes load, disk use, and Guest Tools status. Wide windows place the preview beside the configuration. — [@Nwflower](https://github.com/Nwflower)
- The tray gives each VM a status dot and submenu, follows Windows light and dark mode, and notifies you when a screenshot or a background operation fails. — [@Nwflower](https://github.com/Nwflower)
- Sidebar and empty-preview icons match the macOS version. Installers are grouped by major version, older versions are collapsed, and failed loads can be retried. — [@Nwflower](https://github.com/Nwflower)
- Reduce 4K preview memory use and clear background resources for deleted VMs and expired tasks from long-running sessions. — [@Nwflower](https://github.com/Nwflower)
- Load pages and dialogs on demand to reduce UI refresh and graphics overhead. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Correct storage accounting so both VM files and other data-folder files appear in usage totals. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Change the client license from MIT to Apache-2.0 and provide both standalone EXE and ZIP downloads. — [@Nwflower](https://github.com/Nwflower)

## v0.2.5 — 2026-11-29

[中文](#cn-v0.2.5) | [English](#en-v0.2.5)

<h3 id="cn-v0.2.5">新增功能</h3>

- 运行时下载和更新检查可在 GitHub 不可达时自动回退到 GitCode 镜像。 — [@Nwflower](https://github.com/Nwflower)
- 底部状态栏空闲时显示宿主机内存占用、可用内存、数据盘剩余空间和运行中虚拟机数量。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 重新布局虚拟机主页，集中显示屏幕预览、规格、连接和可复制的技术信息。日志抽屉可拖拽调整高度。 — [@Nwflower](https://github.com/Nwflower)
- 「宿主与运行时」更名为「内核」。应用设置移到独立页面，可选择浅色、深色或跟随系统。 — [@Nwflower](https://github.com/Nwflower)
- 下载检查遵循 Windows 系统代理，在 GitHub API 限流时回退到网页解析，并提供重试。 — [@Nwflower](https://github.com/Nwflower)
- 按实际图形后端显示虚拟机窗口快捷键。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 内置 Inter Variable 并调整 Windows 中英文字体回退，修复默认字重偏轻和混排不一致的问题。 — [@Nwflower](https://github.com/Nwflower)
- 修复 GitCode 将 alpha 运行时误标为正式版时，稳定通道错误提示更新的问题。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.5">New Features</h3>

- Runtime downloads and update checks fall back to the GitCode mirror when GitHub is unreachable. — [@Nwflower](https://github.com/Nwflower)
- The idle status bar shows host memory usage, available memory, free space on the data drive, and the number of running VMs. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Redesign the VM overview around its display preview, specs, connections, and copyable details. Drag to resize the log drawer. — [@Nwflower](https://github.com/Nwflower)
- Rename Host and Runtime to Kernel. Move application settings to a dedicated page with light, dark, and system appearance options. — [@Nwflower](https://github.com/Nwflower)
- Download checks follow the Windows proxy, fall back to GitHub web pages when API rate-limited, and can be retried. — [@Nwflower](https://github.com/Nwflower)
- Show VM window shortcuts for the active graphics backend. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Bundle Inter Variable and adjust Windows font fallback to fix overly light default text and inconsistent Chinese and English typesetting. — [@Nwflower](https://github.com/Nwflower)
- Fix stable runtime update alerts caused by GitCode mislabeling an alpha as a stable release. — [@Nwflower](https://github.com/Nwflower)

## v0.2.4 — 2026-11-29

[中文](#cn-v0.2.4) | [English](#en-v0.2.4)

<h3 id="cn-v0.2.4">新增功能</h3>

- 宿主页显示 Windows 处理器计划是程序优先还是后台服务优先，并可直接打开相应的管理员设置。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 将全屏设为分辨率选项，合并原有的独立全屏开关。 — [@Nwflower](https://github.com/Nwflower)
- 根据屏幕能容纳的尺寸推荐 HiDPI 分辨率，并显示「看起来像 1280 × 800」等逻辑尺寸。无法进入 HiDPI 时提供提示。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟机自行关机或退出时，界面立即更新为已停止。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 正确读取已保存的分辨率、显示器数量、VMware SVGA 后端和不限时的关机等待。多显示器配置可改回一块。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.4">New Features</h3>

- The host page shows whether Windows processor scheduling favors programs or background services, with a shortcut to the administrator settings. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Make Fullscreen a resolution option and fold the separate fullscreen switch into it. — [@Nwflower](https://github.com/Nwflower)
- Recommend HiDPI sizes that fit the screen, label their effective size such as “Looks like 1280 × 800,” and show guidance when HiDPI is unavailable. — [@Nwflower](https://github.com/Nwflower)
- Update the VM status to stopped as soon as the VM shuts down or exits on its own. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Read saved resolution, display count, VMware SVGA, and unlimited shutdown wait correctly. Multi-display configurations can return to one display. — [@Nwflower](https://github.com/Nwflower)

## v0.2.3 — 2026-11-28

[中文](#cn-v0.2.3) | [English](#en-v0.2.3)

<h3 id="cn-v0.2.3">新增功能</h3>

- 命令行并入 `reims-go.exe`。双击打开界面，传入子命令即可在终端使用。 — [@Nwflower](https://github.com/Nwflower)
- 从 CLI 启动的虚拟机由客户端托管。界面未打开时会在托盘启动，提供剪贴板、共享目录和 Windows 10 自动冷重启。 — [@Nwflower](https://github.com/Nwflower)
- 可按虚拟机只读共享 Windows 本地磁盘，默认关闭。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 再次双击客户端会唤起已有窗口。 — [@Nwflower](https://github.com/Nwflower)
- 减少虚拟机状态查询。缩略图生成改为每 15 秒刷新，虚拟机窗口在前台时暂停截取。 — [@Nwflower](https://github.com/Nwflower)
- CLI 启动失败时直接显示原因。 — [@Nwflower](https://github.com/Nwflower)

### 移除

- 停止单独分发 CLI 可执行文件。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.3">New Features</h3>

- Use `reims-go.exe` for both modes. Double-click to open the GUI or pass a subcommand to run it in a terminal. — [@Nwflower](https://github.com/Nwflower)
- The client manages VMs started from the CLI. If the window is closed, it starts in the tray so clipboard sharing, shared folders, and Windows 10 cold restarts remain available. — [@Nwflower](https://github.com/Nwflower)
- Share Windows local drives read-only per VM. The option is off by default. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Launching the client again raises the existing window. — [@Nwflower](https://github.com/Nwflower)
- Reduce VM status polling, refresh thumbnails every 15 seconds, and pause capture while the VM window is in the foreground. — [@Nwflower](https://github.com/Nwflower)
- Print the cause of a failed VM launch directly in the CLI. — [@Nwflower](https://github.com/Nwflower)

### Removals

- Stop shipping a separate CLI executable. — [@Nwflower](https://github.com/Nwflower)

## v0.2.2 — 2026-11-28

[中文](#cn-v0.2.2) | [English](#en-v0.2.2)

<h3 id="cn-v0.2.2">新增功能</h3>

- Guest Tools 2.0 支持图片剪贴板，可在 macOS 内直接挂载共享目录。 — [@Nwflower](https://github.com/Nwflower)
- 可向虚拟机发送中文和 emoji，也可使用宿主机输入法直接输入。 — [@Nwflower](https://github.com/Nwflower)
- 关闭客户端窗口后可在托盘驻留，并从托盘启停虚拟机。 — [@Nwflower](https://github.com/Nwflower)
- 提供 macOS 防休眠开关。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟机详情显示实时 CPU、内存、磁盘占用、运行时长和屏幕缩略图。 — [@Nwflower](https://github.com/Nwflower)
- 根据显示器分辨率和缩放推荐 HiDPI 分辨率。 — [@Nwflower](https://github.com/Nwflower)
- 可预设 macOS 系统语言，应用到恢复模式和设置助理。 — [@Nwflower](https://github.com/Nwflower)
- 虚拟磁盘可在停机时扩容或回收未用空间。 — [@Nwflower](https://github.com/Nwflower)
- 可切换音频后端，并检查宿主机的播放和录音设备。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 设置面板采用 macOS 系统设置式布局，改动可逐项撤销。 — [@Nwflower](https://github.com/Nwflower)
- 缩略图改用更快的格式，减少截图造成的卡顿。 — [@Nwflower](https://github.com/Nwflower)

### 问题修复

- 修正运行中虚拟机的状态识别，使相应的提示和操作保护正常生效。 — [@Nwflower](https://github.com/Nwflower)

### 其他变更

- 运行时候选通道改名为 alpha，并按日构建。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.2">New Features</h3>

- Guest Tools 2.0 adds image clipboard support and mounts shared directories directly in macOS. — [@Nwflower](https://github.com/Nwflower)
- Send Chinese text and emoji to a VM, or type with the host's input method. — [@Nwflower](https://github.com/Nwflower)
- Keep the client in the tray after closing its window and start or stop VMs from there. — [@Nwflower](https://github.com/Nwflower)
- Toggle macOS sleep prevention. — [@Nwflower](https://github.com/Nwflower)
- VM details show live CPU, memory, and disk use, uptime, and a screen thumbnail. — [@Nwflower](https://github.com/Nwflower)
- Recommend HiDPI resolutions from the host display's resolution and scale. — [@Nwflower](https://github.com/Nwflower)
- Set the macOS language in advance for Recovery and Setup Assistant. — [@Nwflower](https://github.com/Nwflower)
- Expand virtual disks or reclaim unused space while the VM is stopped. — [@Nwflower](https://github.com/Nwflower)
- Switch audio backends and check the host's playback and recording devices. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- The settings panel follows a macOS System Settings layout and can undo changes individually. — [@Nwflower](https://github.com/Nwflower)
- A faster thumbnail format reduces stutter during capture. — [@Nwflower](https://github.com/Nwflower)

### Bug Fixes

- Detect running VM state correctly so the corresponding prompts and safeguards apply. — [@Nwflower](https://github.com/Nwflower)

### Chores

- Rename the runtime candidate channel to alpha and build it daily. — [@Nwflower](https://github.com/Nwflower)

## v0.2.1 — 2026-11-28

[中文](#cn-v0.2.1) | [English](#en-v0.2.1)

<h3 id="cn-v0.2.1">新增功能</h3>

- 离线装机辅助盘自动完成抹盘和安装命令。 — [@Nwflower](https://github.com/Nwflower)
- 一键进入或退出恢复模式，可挂载离线镜像或下载在线恢复镜像。 — [@Nwflower](https://github.com/Nwflower)
- Guest Tools 提供 Windows 与 macOS 双向剪贴板和共享文件夹。 — [@Nwflower](https://github.com/Nwflower)
- 可从已关机的虚拟机快速派生独立副本。 — [@Nwflower](https://github.com/Nwflower)
- 新建虚拟机时可导入 VMDK 或 RAW 磁盘。 — [@Nwflower](https://github.com/Nwflower)
- 一键导出已脱敏的排障日志包。 — [@Nwflower](https://github.com/Nwflower)
- 宿主页显示客户端版本并检查更新。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 新建虚拟机默认使用 NVMe，现有虚拟机可一键迁移。 — [@Nwflower](https://github.com/Nwflower)
- CPU 亲和性支持三层混合核心架构。虚拟 CPU 多于性能核时，可自动避开低功耗核。 — [@Nwflower](https://github.com/Nwflower)
- 数据目录位于外置盘或网络盘，或宿主机内存负荷过高时，客户端给出提示。 — [@Nwflower](https://github.com/Nwflower)
- 客户端临时文件集中写到所选数据目录。 — [@Nwflower](https://github.com/Nwflower)

### 安全

- Windows 10 冷重启的控制通道仅向宿主机开放。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.1">New Features</h3>

- The offline installation helper disk runs the erase and install commands automatically. — [@Nwflower](https://github.com/Nwflower)
- Enter or exit Recovery in one click, and mount an offline image or download an online recovery image. — [@Nwflower](https://github.com/Nwflower)
- Guest Tools provides bidirectional clipboard sharing and shared folders between Windows and macOS. — [@Nwflower](https://github.com/Nwflower)
- Quickly create an independent copy of a stopped VM. — [@Nwflower](https://github.com/Nwflower)
- Import VMDK or RAW disks when creating a VM. — [@Nwflower](https://github.com/Nwflower)
- Export a redacted troubleshooting bundle in one click. — [@Nwflower](https://github.com/Nwflower)
- The host page shows the client version and checks for updates. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- New VMs default to NVMe. Existing VMs can migrate to NVMe in one click. — [@Nwflower](https://github.com/Nwflower)
- CPU affinity handles three-tier hybrid CPUs and can avoid low-power cores when vCPUs outnumber performance cores. — [@Nwflower](https://github.com/Nwflower)
- Warn when the data folder is on external or network storage or the host is under memory pressure. — [@Nwflower](https://github.com/Nwflower)
- Keep the client's temporary files in the chosen data folder. — [@Nwflower](https://github.com/Nwflower)

### Security

- Limit the Windows 10 cold-restart control channel to the host. — [@Nwflower](https://github.com/Nwflower)

## v0.2.0 — 2026-11-28

[中文](#cn-v0.2.0) | [English](#en-v0.2.0)

<h3 id="cn-v0.2.0">新增功能</h3>

- 「安装包」页可下载、暂停、续传和删除离线安装包。 — [@Nwflower](https://github.com/Nwflower)
- 首次启动检查 WHPX、显卡和内存，并引导安装运行时。 — [@Nwflower](https://github.com/Nwflower)

### 体验优化

- 默认使用离线安装包，安装引导简化为三步。 — [@Nwflower](https://github.com/Nwflower)
- 按 Windows 可用内存推荐虚拟机内存，在创建、修改和启动前检查。 — [@Nwflower](https://github.com/Nwflower)
- 新建向导先提示重名并增加配置确认页，确认后在后台创建。 — [@Nwflower](https://github.com/Nwflower)
- 宿主页将运行时归并到一个列表，并缓存远程版本列表 10 分钟以减少 API 请求。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.2.0">New Features</h3>

- Download, pause, resume, and delete offline installers from Installers. — [@Nwflower](https://github.com/Nwflower)
- First launch checks WHPX, graphics, and memory before guiding you through runtime installation. — [@Nwflower](https://github.com/Nwflower)

### Improvements

- Default to offline installers and streamline the installation guide to three steps. — [@Nwflower](https://github.com/Nwflower)
- Recommend VM memory based on Windows memory availability and check it before creation, configuration changes, and startup. — [@Nwflower](https://github.com/Nwflower)
- The creation wizard flags duplicate names, shows a confirmation page, and creates the VM in the background after confirmation. — [@Nwflower](https://github.com/Nwflower)
- Consolidate runtimes into one list on the host page and cache the remote list for 10 minutes to reduce API requests. — [@Nwflower](https://github.com/Nwflower)

## v0.1.0 — 2026-11-28

[中文](#cn-v0.1.0) | [English](#en-v0.1.0)

<h3 id="cn-v0.1.0">新增功能</h3>

- 首次发布面向 Windows x64 的单文件桌面客户端，可启动支持 GPU 加速的 macOS 虚拟机。 — [@Nwflower](https://github.com/Nwflower)
- 支持虚拟机列表、启动和关机、分组设置和分步新建。 — [@Nwflower](https://github.com/Nwflower)
- 支持下载、暂停和续传离线安装包。 — [@Nwflower](https://github.com/Nwflower)
- 提供稳定版和候选版的运行时在线安装。 — [@Nwflower](https://github.com/Nwflower)
- 提供宿主体检，虚拟机启动后可自动绑定到性能核。 — [@Nwflower](https://github.com/Nwflower)
- Windows 10 宿主机可在客体内部重启时自动执行虚拟机冷重启。 — [@Nwflower](https://github.com/Nwflower)

<h3 id="en-v0.1.0">New Features</h3>

- Initial single-file desktop client for Windows x64, with GPU-accelerated macOS VMs. — [@Nwflower](https://github.com/Nwflower)
- List, start, stop, and configure VMs, or create one with a step-by-step wizard. — [@Nwflower](https://github.com/Nwflower)
- Download, pause, and resume offline installers. — [@Nwflower](https://github.com/Nwflower)
- Install stable or candidate runtimes online. — [@Nwflower](https://github.com/Nwflower)
- Run host diagnostics and automatically pin VMs to performance cores. — [@Nwflower](https://github.com/Nwflower)
- On Windows 10, automatically cold-restart the VM when the guest requests a restart. — [@Nwflower](https://github.com/Nwflower)
