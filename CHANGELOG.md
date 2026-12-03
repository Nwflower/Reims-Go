# 更新日志 / Changelog

此处记录 Reims-Go 客户端的变更，最新版本在前。便携运行时 `runtime-*` 的更新说明见 [GitHub Releases](https://github.com/Nwflower/Reims-Go/releases)。

Client releases are listed newest first. Release notes for portable runtimes (`runtime-*`) are available on [GitHub Releases](https://github.com/Nwflower/Reims-Go/releases).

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
