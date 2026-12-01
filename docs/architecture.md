# 系统架构（Architecture）

> 技术栈：**Go + Wails（React / TypeScript）**，面向 Windows x86-64，桌面界面与命令行共用同一份 Go 核心。

---

## 1. 设计原则

1. **免编译开箱**：用户仅需单个 `reims-go.exe`，由应用内完成宿主机体检、便携运行时下载、离线安装包获取与虚拟机管理。
2. **包装而非重写引擎**：通过受控子进程调用上游 `reims-ctl`、`reims-util` 与 `qemu-img`，不手写易随上游演进失效的 QEMU 启动参数拼接逻辑。
3. **GUI 与 CLI 单文件同源**：所有业务逻辑下沉在 `internal/`。无参数启动 Wails 桌面窗口，带子命令（`reims-go <subcommand>`）进入命令行模式，供终端、脚本与自动化工具调用。
4. **数据目录隔离**：运行时、下载缓存、虚拟机磁盘、快照与临时文件全部落在用户选定的 `<DataRoot>` 下，不污染系统盘。
5. **同构多语言与语言包扩展**：单一事实源分域 JSON 词表（`locales/`）在编译期同时生成 Go 与 TypeScript 类型安全字典，前后端共用轻量 ICU 消息语法与多跳区域回退链；主程序内置 `zh-CN` 与 `en-US`（默认 `auto` 跟随系统并支持热切换），其他语种通过 L1 声明式语言包插件按需扩展并覆盖桌面界面、Win32 原生浮层、系统托盘与命令行。
6. **跨平台开发友好**：所有 Windows 原生 API（WHPX、注册表、处理器拓扑、进程亲和性、系统代理、托盘）严格隔离在 `*_windows.go`，提供 `*_other.go` 桩实现，确保非 Windows 环境也能执行 `go build` 与 `go test ./...`。

---

## 2. 总体分层

```mermaid
flowchart TB
    subgraph UI["交互层"]
        GUI["Wails 桌面界面\n(frontend/src, React + Vite)"]
        CLI["命令行模式\n(internal/cli, 与 GUI 同 exe)"]
    end

    subgraph Core["Go 核心服务层 (internal/)"]
        Orchestration["app/ & vmstart/\n编排、任务、监控、启动准备"]
        Host["host/ & netproxy/\nWHPX/内存/GPU/大小核体检、代理"]
        Assets["runtime/ & installer/\n便携运行时与离线安装包管理"]
        Engine["driver/reims/ & opencore/\nreims-ctl/qemu-img 包装与引导预设"]
        Bridge["qmp/ guesttools/ thumb/ tray/\n键入/截屏/冷重启、剪贴板/WebDAV、托盘"]
    end

    subgraph External["独立子进程运行时 (<DataRoot>/runtimes/)"]
        ReimsCtl["reims-ctl.exe + reims-util.exe"]
        QEMU["qemu-system-x86_64.exe + qemu-img.exe"]
    end

    GUI --> Orchestration
    CLI --> Orchestration & Host & Assets & Engine
    Orchestration --> Host & Assets & Engine & Bridge
    Assets --> ReimsCtl
    Engine --> ReimsCtl & QEMU
    Bridge --> QEMU
    ReimsCtl --> QEMU
```

---

## 3. 模块与目录职责

| 路径 | 职责 |
| :--- | :--- |
| `main.go`、`console_*.go` | 统一入口：无参数启动 Wails GUI，带子命令进入 `internal/cli`；处理 GUI 子系统下的父控制台句柄接管 |
| `internal/app` | Wails 绑定与桌面编排（启停、安装、快照、CoW 派生、磁盘扩容/回收、SSH、脱敏排障包、任务状态、运行监视） |
| `internal/vmstart` | GUI 与 CLI 共用的启动前准备：提交内存预检、离线辅助盘、恢复模式引导、客体语言重放、WHPX 兼容处理、启动后 CPU 绑核 |
| `internal/cli` | 命令行子命令实现、单实例参数解析与向界面进程交接 `vm start` |
| `internal/host` | 宿主机体检与硬件调优：WHPX 检测与 UAC 启用、提交内存预检、Vulkan ICD 扫描、三层大小核拓扑与实时绑核、显示器 HiDPI 推荐、音频与磁盘总线探测、窗口置前、IME 文本钩子 |
| `internal/networkbridge`、`internal/packetbridge` | 原生网桥/TAP 的隔离提权与事务恢复，以及基于本机 Npcap 的独立有线/WLAN 出口；行为、依赖和验收边界见 [网络管理](networking.md) |
| `internal/runtime` | 便携运行时拉取（GitHub Releases）、原子解压、多版本切换与子进程环境变量构造 |
| `internal/fetch` | 发布附件下载：HTTP `Range` 续传与按发布页 `SHA256SUMS.txt` 强制校验，运行时安装与应用内更新共用 |
| `internal/selfupdate` | 应用内更新：把已校验的新版 `reims-go.exe` 换入运行中程序的位置、重新拉起与残留清理 |
| `internal/installer` | 包装 `reims-util --json` 实现 macOS 离线安装包查询、宿主机直连下载、断点续传、互斥锁保护与缓存清理 |
| `internal/driver/reims` | `reims-ctl` 与 `qemu-img` 受控子进程包装、输出解析、快照/派生/导入操作、日志与配置脱敏 |
| `internal/qmp` | QMP 客户端：键盘键入、截屏与 Win10 冷重启监视 |
| `internal/guesttools` | 本地回环鉴权 HTTP/WebDAV 服务：图文双向剪贴板、共享目录、Windows 盘符只读共享、防休眠开关与 `REIMSTOOLS` 辅助盘生成 |
| `internal/opencore` | 改写 OpenCore 镜像中的 `prev-lang:kbd`，实现系统外预设 macOS 语言 |
| `internal/netproxy` | 统一 HTTP Transport：优先环境变量代理，回退读取 Windows 系统代理配置 |
| `locales/`、`cmd/i18ngen` | 单一事实源分域 JSON 词表（含译者上下文 `$comment` 与 Apple macOS 官方多语种词汇表）及编译期前后端字典代码生成器 |
| `internal/config`、`internal/i18n` | 应用配置持久化（`reims-go.json`）、轻量 ICU 格式化引擎、多跳语言回退链与带稳定排障码的结构化错误（`CodedError`） |
| `internal/thumb`、`internal/tray`、`internal/version` | 4K 截屏行级缩放预览、Windows 系统托盘常驻、版本信息与新版本检查 |
| `frontend/src` | 桌面界面：`components/`（页面与对话框）、`ui/`（Radix 基件封装）、`lib/`（格式化、日志与任务）、`styles/`（设计令牌） |
| `patches/` | 上游临时补丁队列与 PR 跟踪，见 [`patches/README.md`](../patches/README.md) |
| `scripts/` | 便携运行时打包、二进制裁剪与符号分离、MSYS2 源码归档、`alpha` 准入与冒烟脚本，以及 `scripts/debug/` 本地调试目录管理与卫生校验脚本 |

---

## 4. 关键机制与安全边界

### 4.1 启动编排与单实例交接
- `internal/vmstart` 承载 GUI 与 CLI 共用的启动步骤；只有常驻进程才能维持的能力（Guest Tools 桥接、Win10 冷重启监视）由界面进程托管。
- CLI 执行 `vm start` 时，默认交由桌面进程启动：界面已在运行时通过 Wails 单实例锁（`WM_COPYDATA`）发消息不弹窗拉起；未运行时以 `--background` 启动隐藏到托盘的后台界面进程，结果经 `<DataRoot>\tmp\cli-start-*.json` 回传并带退出码返回。
- 仅在 CLI 显式指定 `--data-root` 时由命令进程直接启动，此时不包含 Guest Tools 桥接与 Win10 冷重启监视。
- `reims-go.exe` 编译为 Windows GUI 子系统程序，命令行模式下保留调用方管道/文件句柄，缺失时通过 `AttachConsole` 挂载父控制台；在交互式 PowerShell/cmd 中加 `| Out-Host` 可等待命令执行完毕。

### 4.2 两条隔离的 QMP 通道
- **短连接控制通道**：上游 `reims-ctl` 为每台 VM 创建 Winsock `AF_UNIX` 套接字 `qmp.sock`。由于 QEMU 单个 `-qmp` 同一时间只服务一个客户端，键入（`qmp.TypeIntoVM`）与截屏（`qmp.Screendump`）按 VM 串行复用短连接，键入期间暂停截屏。
- **Win10 冷重启监视通道**：Windows 10 19045 缺少 `WHvResetPartition`，客体热重启会导致 WHPX 退出异常。在 Win10 宿主上，启动时附加 `-no-reboot` 并另开一条独立的 `AF_UNIX` QMP 通道监听重启退出事件，干净退出后自动重新拉起。使用 `AF_UNIX` 而非 TCP，避免客体经 SLIRP 的 `10.0.2.2` 访问宿主机监控接口。

### 4.3 Guest Tools 与宿客安全边界
- Guest Tools 服务仅监听 `127.0.0.1`，每台虚拟机分配独立的 256-bit 随机 Token（Bearer / Basic 鉴权）。
- WebDAV 共享目录（`/dav/<vm>/`）严格校验路径防目录穿越；Windows 盘符只读共享（`/dav/<vm>/drives/<盘符>/`）默认全部关闭，服务端同时限制 HTTP 写方法与只读打开标志、校验持久化 Volume GUID 防盘符漂移、限制 `PROPFIND Depth` 并校验 Junction/符号链接解析目标仍在授权盘符内。

### 4.4 宿主机体检与硬件调优
- **免提权 WHPX 检测**：通过 `WinHvPlatform.dll`（`WHvGetCapability`）与系统功能查询判断状态，仅在缺失且用户确认时通过 `ShellExecuteW(..., "runas", ...)` 触发 UAC 启用。
- **提交内存预检**：通过 `GlobalMemoryStatusEx` 检查可用提交内存（`AvailPageFile`），因为 QEMU 在 Windows 上会一次性提交整块客体内存；建机时推荐安全档位，启动前余量不足时提前拦截。
- **GPU 与大小核**：扫描注册表 Vulkan ICD 并过滤虚拟显示适配器；解析 `GetLogicalProcessorInformationEx` 识别 P / E / LP-E 三层混合核心，支持按 VM 实时调整进程亲和性，避免超售卡顿。

### 4.5 应用内更新
- 界面启动后检查一次新版本，之后每 6 小时检查一次（后端缓存 10 分钟），只看 `vX.Y.Z` 正式版，忽略草稿与预发布。有新版本时侧栏顶部显示更新胶囊卡片，关于页提供同样的操作。
- 下载作为 `app-update` 任务进行，落在 `<DataRoot>\downloads\app\`，支持取消后续传。发布页没有 `SHA256SUMS.txt`、或文件与其中记录不符时拒绝安装；安装前再次校验，防止下载后被改动。
- 安装不依赖独立的更新程序：Windows 不允许覆盖运行中的 exe，但允许重命名，因此把运行中的程序改名为 `<exe>.old`，把新文件放到原路径（失败即回滚），再以 `--wait-pid=<旧进程 PID>` 拉起新程序后退出。新进程先等旧进程退出再占用单实例锁，启动后清理 `.old` 与下载文件。程序文件名若仍是发布时的带版本号名称（`reims-go-vX.Y.Z-windows-amd64.exe`），更新后改为新版本的名称；其他名称（如 `reims-go.exe`）保持不变，指向它的快捷方式继续有效。
- 虚拟机是独立进程，更新期间继续运行；Guest Tools 桥接与输入法桥接在新界面启动后自动恢复。Win10 冷重启监视不会接回已在运行的虚拟机，这些虚拟机下次客体重启后需要手动启动，确认对话框会提示。
- 开发构建（`wails dev`，`dev` 标签）与非 Windows 平台不支持应用内更新；程序所在目录不可写（如未提权的 `Program Files`）时提示改为手动更新。

### 4.6 资源回收与内存约束
- 按 VM 生命周期分配的状态（缩略图锁、Guest Tools 注册与 WebDAV handler、进程采样、绑核记录、文本队列与 worker）在删除 VM 或轮询发现外部删除时立即回收。
- 日志监视器对单行无换行输出设 **64 KiB** 内存上限（原始日志文件完整保留）；已结束任务在 10 分钟后从前后端状态中清理。
- 4K 屏幕预览采用按行流式缩放降低单帧分配；手动复制截图仍保留全分辨率。不在热路径中人为调用 `debug.FreeOSMemory`。

### 4.7 数据目录版本与迁移
- `<DataRoot>\.reims-go-data.json` 记录数据布局版本 `data_version`，以及最后一次提升它的应用版本 `written_by`。它不放进 `reims-go.json`，因为配置每次保存都会按结构体整体重写，旧版本会丢掉不认识的字段。
- 每个版本都带着从旧布局升到自身布局的全部迁移步骤（`internal/datamigrate`），GUI 与 CLI 启动时、读取数据之前按版本号依次执行。步骤必须可重复执行；某步失败时，版本号停在最后一个成功的步骤，下次启动从那里继续。用户可以从任意旧版本直接升到新版本。
- 数据目录的版本高于本程序所知时（降级运行），不做任何改动，只记一条日志。
- 只有删除很老的迁移步骤之后，才需要「最低迁移版本」：新版本根据 `data_version` 判断，并提示先安装某个中间版本。这个判断看的是数据本身，所以直接下载新版本运行也会生效。
- 现有步骤：v1 为 reims-ctl 管理的每台 VM（目录含 `vm.toml`）补写驱动归属标记，见 [plugin-architecture.md](plugin-architecture.md) 的「VM 归属」。

---

## 5. 与上游 `reims-vgpu` 的边界

| 层次 | 归属 | 职责 |
| :--- | :--- | :--- |
| **虚拟化引擎与内核** | 上游 [`steelbrain/reims-vgpu`](https://github.com/steelbrain/reims-vgpu) | vGPU 设备、`metal2vulkan`、Guest Kexts、OpenCore 引导、QEMU WHPX 补丁、`reims-ctl` / `reims-util` 核心 CLI。底层缺陷以临时补丁记录并优先向上游提交 PR。 |
| **桌面产品与便携分发** | 本仓库 `reims-go` | Windows 免编译便携运行时打包与 `alpha`→`stable` 通道筛选、数据目录隔离、硬件体检与自动调优、离线安装包管理器、桌面界面与命令行外壳、Guest Tools、恢复点与 CoW 工程工作流。 |

> 关于面向第三方扩展的插件系统演进构想，另见草案 [`docs/plugin-architecture.md`](plugin-architecture.md)。
