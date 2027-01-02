# D8 桌面 Core 与按需 UI 解耦、原生监督独立及 `reims-host` 制品分层

状态：生效
取代：无

## 背景

在引入原生模式与 ReimsOS 微宿主支持后，客户端一度形成两个割裂的主体：常驻 Wails / WebView2 的桌面进程 `reims-go` 与独立外部进程 `reims-native-agent`。这种结构存在三重问题：平时关闭主窗口退居托盘时，Wails v2 单窗口模型无法彻底释放 WebView2 进程树与渲染内存，造成长期后台内存占用；命名上 `reims-native-agent` 与桌面内既有 AI 自动装机与计算机操作会话（Agent Session）产生概念冲突；桌面交接链与原生模式故障守护链尚未完全闭合，独立常驻看门狗、独立 Restart Manager Broker 与受信任桌面自动重拉链仍存在实现缺口。

经双模型独立架构审计与本机 Windows 10 实测基线确认：Windows 上 `-H=windowsgui` 桌面可执行文件早期分发纯 Go 角色实测 Working Set 约 `19.07 MiB`、句柄 `176`、模块 `22`（未加载 `gdiplus.dll` 与 `comctl32.dll`），且重定向 `stdout`/`stderr` 与退出码（`0`/`1`）均可正常工作；Linux 桌面构建在 ELF 层面强链接 GTK3、WebKitGTK 与 libsecret，无法作为 ReimsOS 微宿主所需的轻量零 GUI 依赖制品；原生模式若由长期存活的 Desktop Core 原地兼任监督进程，会破坏冻结规格的进程死亡恢复前置条件并扩大 Watchdog 故障强停的影响半径。

## 决定

采用统一领域源码、桌面 Core 与按需 UI 解耦、原生监督角色保持独立 OS 进程、按平台分层发行制品的统一架构，并将无头宿主监督与微宿主运行时正式定名为 `reims-host`：

1. 将原 `cmd/reims-native-agent` 的核心命令与监督入口收敛至共享内部包 `internal/hostcli`，正式制品定名为 `reims-host`；过渡期保留 `cmd/reims-native-agent` 作为薄兼容转发入口，确保既有脚本、测试与 CleanLogin 未消费启动项平滑兼容。
2. Windows 桌面发行在实测验证通过后由单一 `reims-go.exe` 通过早期入口分发承载全部独立进程角色（Desktop Core、`--desktop-ui`、`reims-host` 原生监督、独立常驻看门狗、独立 RM Broker、CLI 与私有 worker），同时保留 `cmd/reims-host` 独立构建目标。
3. Linux 与 ReimsOS 发行永久保留零 GTK、零 WebKitGTK、零 Wails 链接依赖的独立精简 `cmd/reims-host` 制品，与桌面共享同一套领域包代码。
4. 通过零 Wails 依赖的 `internal/uihost` 接口彻底解耦 `internal/app` 对 `github.com/wailsapp/wails/v2` 的全部直接导入（含运行期调用与 `SecondInstanceData`），设立独立无副作用 `//go:build bindings` 绑定生成入口与可序列化远程 DTO 白名单契约，排除 `PluginAssetHandler` 等桌面装配方法。
5. Windows 先行落地桌面 Core 与按需 `--desktop-ui` 解耦：Desktop Core 以纯 Go 常驻进程持有单实例、系统托盘、VM 领域服务与插件管理，`--desktop-ui` 作为唯一运行 Wails / WebView2 的薄视图子进程按需拉起，并在关闭进托盘或 `--background` 时确定性退出以释放本应用所属 WebView2 进程树；macOS 与 Linux 在各自原生生命周期独立验证完成前保留既有 Wails 桌面生命周期。
6. Core 与 `--desktop-ui` 间采用版本化全双工多路复用安全本地 IPC（Windows 仅当前用户 DACL Named Pipe；Unix `0600` Domain Socket 加对端身份校验），控制帧与大载荷（插件文件与静态资产流式通道）分离；文件对话框、剪贴板、窗口控制与 UI 健康检测优先留在 UI 侧，严禁在持有业务锁或单锁串行通道上等待 UI 回调导致重入死锁。
7. 原生模式继续由独立 OS 进程（`reims-host` 监督角色）独占 `RuntimeJob`、软件 DirectWrite 主路径遮罩（含 GDI 回退）、退出热键与原生 WAL，并补齐独立常驻 Watchdog、独立 RM Broker 与支持版本化文件名及固定角色枚举的受信任重拉契约；严格保持既有安全交接顺序（冻结排空、全驱动重枚举校验、独立监督与常驻守护就绪、遮罩同步绘制与认证 ACK、桌面退出释放后台资源、回收宿主并启动 VMM、确认退出并幂等恢复后重拉受信任桌面）。
8. 单实例锁归 Core 独占，DataRoot 继续沿用共享与迁移锁协议，禁止 Core 长期独占位置锁阻断 CLI 与迁移，所有 VM 写入口（含 CLI）统一纳入跨进程准入协议；ReimsOS 提权 UEFI 与 `BootNext` 写事务不混入普通 Core IPC，由单次 UAC 授权的窄权限辅助进程在单一事务上下文内原子完成写入、读回、交接与回滚。

## 后果

- Windows 用户关闭窗口进托盘即可彻底释放本应用 WebView2 进程树，后台常驻内存降至纯 Go Core 量级，同时保留现有 React 前端观感、插件 UI 与拖放能力。
- 原生模式的故障恢复边界与冻结规格完全一致，Supervisor、常驻 Watchdog、RM Broker 与 Desktop Core 各司其职，任一视图或监督组件故障均不会扩大强停范围或破坏 WAL 幂等恢复。
- `internal/app` 彻底摆脱 Wails 运行时依赖，架构测试强制守护 DTO 可序列化与分层红线，Linux 与 ReimsOS 精简制品不受桌面库膨胀影响。
- 目录变更监听仅用于优化外部创建与删除 VM 清单发现，与驱动事件、进程退出监听及低频一致性校验协同，不取代全部轮询职责。

## 重审条件

当 Wails 升级至支持单进程内经真机实测可完全彻底回收全部 WebView2 子进程且与独立 DirectWrite 遮罩线程零冲突的架构，或 macOS 与 Linux 完成各自原生后台激活与托盘或 Dock 生命周期独立验收并准备统一切换时。
