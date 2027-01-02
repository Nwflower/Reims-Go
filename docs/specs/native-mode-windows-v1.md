# Windows 与 Linux 宿主原生模式架构规格（v1.5）

状态：已冻结（v1.5）
适用范围：Reims-Go 客户端宿主编排层与独立轻量监督进程 `reims-native-agent`（Windows x64 主链路 + Linux x64 零重启对等链路）
关联决策：D1、D3、D6、D7

## 1. 目标、非目标与硬性边界

本规格定义「方案三终版」宿主原生模式（Windows 宿主零重启退出与可选洁净登录态，以及同状态机复用的 Linux 宿主零重启原生模式）。产品目标是在不要求用户离开当前操作系统的前提下，尽可能释放非必要宿主后台内存、提交电荷（Commit Charge）、显存与桌面合成争抢，同时提供统一的全屏软件渲染遮罩、可配置退出热键与防黑屏自愈保障。

硬性红线如下。

- 写域严格限于本仓库与独立产物目录，不直接修改底层虚拟化引擎或图形库源码；引擎侧协议增量通过能力协商接入，旧版运行时下干净降级。
- 许可证严格遵守 Apache-2.0 边界：`Reims-Go` 与 `reims-native-agent` 源码保持 `Apache-2.0`；禁止将 GPL、AGPL、CC-BY-NC-SA 或无许可证第三方源码复制入仓；MIT、BSD、Apache 生态项目（如 `AnyFSE`、`FullScreenExperienceShell`、`cage`、`gamescope`）仅在核查归属与声明后参考设计或按外部进程边界调用；`reims-vmm`（`AGPL-3.0-only`）与 `reims-vgpu`（`GPL-2.0-or-later OR LGPL-3.0-or-later`）仅作为外部便携运行时按进程/协议边界调用。
- 默认资源回收严禁对 GPU、浏览器、Electron、输入法、安全软件或全局钩子进程调用 `NtSuspendProcess`，避免触发 WDDM `vidmm` 死锁或蓝屏 `0x10E`、零提交电荷释放以及退出热键锁死。
- 全屏渲染路径严禁启用 `VK_EXT_full_screen_exclusive`，始终使用无边框全屏（Borderless Fullscreen），依赖 DWM / DXGI Independent Flip 与 MPO 自动接管，保证弹出软件渲染遮罩时零模式切换黑闪。
- 所有未经真机实测的结论一律标注「待验证」；已在本机实测的数据必须注明硬件与系统版本口径。

## 2. 统一交互契约与进入前置条件

Windows 原生模式、Linux 零重启原生模式与独立微宿主模式共享同一套用户交互与状态机语义。

### 2.1 v1 进程所有权与并发准入门禁（杜绝 Wails 退出误杀托管 VM）

在现有架构中，Wails 主进程退出会经由 `internal/app/app.go`、`internal/app/plugins_flow.go`、`internal/plugin/manager.go` 与 `internal/plugin/sidecar.go` 终止全部活跃插件 sidecar，而 `internal/linux/sidecarbridge/run.go` 退出时的 `defer drv.Close()` 会进入 `internal/linux/vmmdriver/sessions.go` 强杀全部活动会话；此外 `Sessions.supervise` 仅在 `ready` 握手完成后才发布运行会话，存在并发窗口。

为此，v1 复用 `internal/app/quit_flow.go` 的启动计数与退出互斥模式，执行严格的原子准入门禁：

1. 恢复互斥前置校验：非阻塞尝试核验 `recovery_lock` 未被占用且磁盘不存在未闭合的 `session-journal.json`（若存在旧恢复流程或未清理账本，必须先完成或等待旧恢复结束，严禁覆盖旧账本或并发起新会话）。
2. 原子关闭准入门闸：拒绝新的 `StartVM`、`ResumeVM`、`CreateVM` 及磁盘/挂起变更请求。
3. 排空在途操作：等待当前所有在途启动、恢复与 `supervise` 握手彻底完成。
4. 全量重枚举核验（严禁吞错降布尔）：向全部已注册驱动并发执行显式带错误返回的状态查询；严禁直接复用会把错误折算为 `false` 的既有保活探测（如 `internal/plugin/sidecar.go` 与 `internal/linux/sidecarbridge/bridge.go` 中的布尔回退路径），必须完整保留错误与未知态；仅允许对「已停止」或「已持久挂起」的目标 VM 发起进入。
5. 失败闭环（Fail-Closed）：若任一驱动报告存在运行中 VM、或任一枚举调用失败/返回未知状态，立即拒绝进入原生模式并重新打开准入门闸；在 Wails 真正退出前的任意取消或失败路径，均须恢复准入门闸。

### 2.2 阶段交互与三按钮能力门控

| 阶段 | 负责方 | 用户可见行为 | 关键不变量 |
| --- | --- | --- | --- |
| 进入原生模式 | `reims-native-agent` | 全屏逐显示器软件渲染遮罩（零 DIB 半透背景 + 居中 DirectWrite 卡片）与阶段进度条 | 零 WebView2、零 GPU 争抢；基线常驻 ~6–10 MiB，弹罩峰值 ~18 MiB（Windows 10 实测）；客体运行期释放渲染表面 |
| 等待客体呈现 | `reims-native-agent` + 运行时适配器 | 遮罩显示实时引导与首帧阶段，超时后提供「继续等待 / 返回桌面 / 安全退出」操作 | 禁止仅凭控制面 `ready` 撤罩，按第 3.3 节首帧门控撤罩 |
| 客体全屏运行 | 客体运行时窗口 | 无边框全屏接管输入与显示 | DXGI Independent Flip / MPO 路径，零独占模式黑闪 |
| 触发退出菜单 | 多通道去重热键服务 + `reims-native-agent` | 按下配置退出热键（默认 `Ctrl+Shift+F`）捕获并释放当前修饰键、屏蔽客体输入并弹出全屏三按钮卡片 | 保留用户自定义热键，同时覆盖 QEMU 与带原生显示窗口的托管实例；卡片获得键盘焦点并支持 `Esc` / 方向键 / `Enter` |
| 三按钮动作 | 退出 / 挂起 / 取消 | 实时显示关机、挂起或恢复进度，完成后按单恢复所有者协议恢复宿主机桌面与主界面 | 强停须绑定会话代次并经用户显式确认；取消在毫秒级撤罩并将焦点归还客体 |

三按钮能力门控如下。

| 按钮 | 行为 | 能力门控与状态语义 |
| --- | --- | --- |
| 退出（Shutdown） | 发送单次优雅关机请求并显示等待进度；超时后返回退出卡片提供「继续等待 / 强制关闭」，选择「继续等待」或再次确认等待绝不重复注入 ACPI | 所有运行时均可用；强停前必须在驱动同一 VM 锁内校验 `expectedSessionGen` 并等待进程真正退出 |
| 挂起（Suspend） | 仅在运行时与 GPU 共同确认支持掉电持久快照时可用；先做磁盘空间预检、写临时文件并 `Sync`、原子提交并校验指纹，再终止 VMM | `CapSnapshot` 仅表示磁盘快照，绝不等价于整机持久挂起；当前 `reims-vmm` 的 `vm_snapshot_save` 默认返回不支持且 NVIDIA+Win 虚拟 GPU 地址层尚未就绪，v1 对不满足条件的实例禁用持久挂起并标明原因 |
| 暂停到后台（Park，可选） | 仅在目标运行时拥有独立于 `reims-native-agent` 生命周期的监督者、持久控制通道与磁盘锁移交能力时开放 | v1 无法安全移交控制权与磁盘锁的驱动关闭 Park 入口 |
| 取消（Cancel） | 释放输入屏蔽并撤除选择卡片：若首帧门控已通过则撤罩并将前景焦点归还客体窗口（返回 `ActiveGuest`）；若处于首帧前逃生（`PreFrameEscape`）则保持遮罩并返回 `WaitFirstFrame`，绝不绕过首帧门控 | 始终可用，支持 `Esc` 快捷取消 |

## 3. 前置代码断点修复（Phase 0）

在接入原生模式编排前，必须完整打通三处已定位断点，确保托管型 `reims-vmm` 与传统 QEMU 运行时遵循一致的显示、热键、关机与首帧契约。

### 3.1 断点一：托管型实例全链路打通显示与热键

当前断点横跨五层：`internal/linux/cmd/reims-driver-linux-fyrun/plugin.json` 仅声明 `windows/amd64` 且无 `native_display`；`internal/driver/sidecar_driver.go` 的 `normalize` 在实例能力为空时会恢复为 manifest 全集；`internal/linux/sidecarbridge/bridge.go` 未注册显示 RPC；`internal/app/fullscreen_hotkey_flow.go` 注册与回调均校验 `RunningPID() != 0` 且 `internal/host/ime_coalesce.go` 的 `IMETarget` 不携带会话代次；`internal/app/thumbnail_flow.go` 与 `frontend/src/lib/endpoints.ts` 对 `hosted` 直接禁用全屏。

修复遵循 D3 原则，将显示与关机拆分为独立接口并补齐完整身份闭环：

```text
1. 能力位与独立接口（internal/driver/driver.go + internal/driver/capability.go）：
   CapNativeDisplay = "native_display"

   type NativeDisplayState struct {
       SessionGen          uint64
       WindowGen           uint64
       DisplayPID          uint32
       ProcessCreateTime   uint64 // Windows 100ns FILETIME / Linux starttime
       Active              bool
       WindowCreated       bool
       Fullscreen          bool
       FullscreenPresented bool
       Width               int
       Height              int
       FrameCount          uint64
       HWND                uint64
   }

   type NativeDisplayDriver interface {
       DisplayState(ctx context.Context, name string) (NativeDisplayState, error)
       SetFullscreen(ctx context.Context, name string, fullscreen bool) (bool, error)
       FocusDisplay(ctx context.Context, name string) error
   }

   type GracefulShutdownDriver interface {
       RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error
       ForceStop(ctx context.Context, name string, expectedSessionGen uint64) error
   }

2. 可信身份派生与 PID 所有权边界：
   - 宿主绝不盲信外部 Sidecar 上报的任意 PID 去修改宿主窗口或进程属性；
   - 宿主仅从可信来源派生或核验 (DisplayPID, ProcessCreateTime)：对于内置驱动由宿主直管句柄取得；对于 Sidecar 驱动，仅接受登记在宿主 `host/vm.spawn` 启动表或经内核父子进程树核验属于该 Sidecar 的子进程 PID，且 `GetProcessTimes` 返回的创建时间与注册记录完全一致；
   - 若外部插件未通过上述所有权核验，宿主拒绝直接操作其窗口句柄，仅允许插件在自身受控窗口内响应 `driver/setFullscreen` 与 `driver/focusDisplay`；对旧插件缺失 `native_display` 能力时直接返回明确不支持错误。

3. 实例能力非空收窄与完整五层接线：
   - Manifest（internal/linux/cmd/reims-driver-linux-fyrun/plugin.json）：声明 `native_display`；
   - 实例收窄：因为 `SidecarDriver.normalize` 会把空能力列表回填为 manifest 全集，托管驱动在 `driver/list` 与 `driver/show` 中必须始终返回非空能力列表（无窗口实例显式返回不含 `native_display` 的非空列表，如 `["hosted","console",...]`），宿主在执行任何 `NativeDisplayDriver` 操作前均再次校验实例级 `HasCapability(info.Capabilities, CapNativeDisplay)`；
   - Sidecar RPC（internal/linux/sidecarbridge/bridge.go + internal/driver/sidecar_driver.go）：完整注册并透传 `driver/displayState`、`driver/setFullscreen`、`driver/focusDisplay`、`driver/requestGracefulShutdown`、`driver/forceStop`；
   - 热键身份闭环（internal/host/fullscreen_hotkey.go + internal/app/fullscreen_hotkey_flow.go）：扩展热键目标身份结构体（独立于仅含名称/目录/PID 的 `IMETarget` 或在其外包装 `HotkeyTarget`），保存 `(DriverID, VMRef, SessionGen, DisplayPID, ProcessCreateTime)` 并在热键触发回调原样回传；`onFullscreenHotkey` 触发时按完整身份核对当前前台 HWND 归属进程 PID、创建时间与有效会话代次，彻底消除托管实例拒绝与 PID 复用误触；
   - 宿主与前端门禁：internal/app/thumbnail_flow.go 对 `CapHosted` 实例经 `driver.NativeDisplayDriverOf` 路由；frontend/src/lib/endpoints.ts 将 `fullscreen` 改为 `!headless && (!hosted || hasCap(caps, 'native_display'))`。
```

### 3.2 断点二：优雅关机拆分与控制面写入竞态闭环

针对 `internal/linux/vmmdriver/control.go`、`internal/linux/vmmdriver/driver.go` 与 `internal/android/androiddriver/driver.go` 的既有调用链路，以及 `ControlClient.Call` 的异步管道写入竞态，执行以下修复：

- 策略矩阵：交互式关闭与原生模式退出调用 `RequestGracefulShutdown(ctx, waitTimeout)`，绝不超时自动强杀；旧非交互 CLI 的显式 `--force` 与 `Delete` 销毁路径显式调用 `ShutdownForce`；无交互超时策略须通过显式参数声明，默认不静默强停。
- 原子占位与三态写入（杜绝重复 ACPI）：首次发送前按 `currentSessionGen` 通过原子 CAS 占用该代次的唯一 ACPI 发送权（拦截并发重复请求）；写前直接失败归入 `not_sent`（释放占位允许重试），收到引擎明确应答归入 `sent_ack`，其余所有无法证明未送达的情形（写管道阻塞/取消竞态、写入成功但 ACK 丢失、等待响应超时）一律归入 `indeterminate` 并保持该代次占位。用户从超时提示返回 `ExitPrompt` 后选择「继续等待」或再次点击退出，只要当前代次处于 `sent_ack` 或 `indeterminate`，仅继续等待进程退出而绝不重复注入 ACPI。
- 锁内代次强停校验：`ForceStop(ctx, name, expectedSessionGen)` 必须在驱动的 `vmLocks.Lock(name)` 互斥锁内比对 `expectedSessionGen == sess.SessionGen` 后才发送 `shutdown {"mode":"force"}` 或 `Kill`，防止校验与执行间同名 VM 重启导致误杀新会话。
- 退出确认先行：无论是优雅关机还是用户确认强停，必须经过独立的「等待进程退出」状态并确认 `<-client.Done()` 返回后，才允许释放磁盘锁并进入 `RestoreHost`。

### 3.3 断点三：控制面事件分发器与带窗口代次的首帧门控

升级 `internal/linux/vmmdriver/control.go` 的 `readStdout` 管线与 `FirstFrameGate`：

- 有界事件分发器：保留结构化 RPC 错误码（`Code` + `Message`）；对 `display.first_frame` 按 `window_gen` 做代次锁存；对 `display.window_state`、`input.hotkey` 与 `state` 提供有界环形预订阅缓存与非阻塞派发；断流时广播 EOF/断开通知；未知事件安全记录并忽略。
- 窗口代次失效机制：每当引擎推送新的 `display.window_state`（窗口销毁重建或 `window_gen` 递增），客户端立即清空旧 `window_gen` 的首帧锁存，重新等待当前 `window_gen` 的 `display.first_frame` 确认。
- 启动前能力探测：`reims-vmm` 对未知 CLI 参数直接报错退出，新启动参数必须在启动前由运行时 manifest 能力声明或独立 probe 探测确认，绝不依赖启动后的 `hello`。
- 客体主动重启（退出码 `10`）：自动冷重启时必须转移回 `LaunchRuntime`，由新进程创建新会话、递增 `session_gen`、重置 `window_gen` 并清空旧首帧锁存，再进入 `WaitFirstFrame`。

| 路径 | 判定条件 | 降级与异常逃生 |
| --- | --- | --- |
| 新版 `reims-vmm`（具备 `display.first_frame` + `display.window_state`） | 同时满足：当前 `session_gen` 与 `window_gen` 一致 + 收到该代次 `display.first_frame`（`window_created == true && fullscreen_presented == true && frame_count >= 1`）+ 目标显示器无边框全屏几何匹配 + 窗口非最小化可见 | 窗口重建清空锁存并重等；显示器热插拔重新对齐几何；超时弹出逃生菜单 |
| 旧版 `reims-vmm`（明确标注 `heuristic_fallback`） | 100 ms 轮询 `display.info` 满足 `active == true && frame_count >= 1 && width > 0 && height > 0`，并经 `DisplayWindowFilter{AllowMinimizedRestored: false}` 确认存在非最小化可见顶层窗口且完成无边框全屏 | 超时弹出「继续等待 / 切到窗口检查 / 安全退出并恢复桌面」 |
| QEMU macOS 适配器（`heuristic_fallback`） | 进程树可见非最小化顶层窗口出现、无边框全屏几何生效、QMP 状态为 `running` 且通过有界视觉稳定窗（不将其等同于引擎级真实首帧呈现） | 超时同样弹出逃生菜单，绝不死锁黑屏 |

## 4. 独立监督进程、Job 隔离与故障接管状态机

### 4.1 架构分层、包预算与共享渲染原语

严格遵循 D1（单文件 <= 750 行）、`internal/archtest/layering_test.go`（向下单向 DAG）与 `internal/archtest/package_budget_test.go`（单包 <= 25 个生产文件，不增长 `internal/app` 字段/方法预算）。所有新增子包与入口逐一登记到 `packageTier`，Tier 2 绝不反向依赖 Tier 3/4。

```text
包层级登记规划：
  Tier 1（叶子设施，单包 <= 25 文件，单文件 <= 750 行）：
    internal/nativemode/journal      — 双锁（session_lock + recovery_lock）与逐项 WAL 恢复账本
    internal/nativemode/reclaim      — 双层优雅回收引擎（RM Broker Tier A + WM_CLOSE Tier B）与 Linux 作用域回收
    internal/nativemode/budget       — 物理内存 / 提交电荷 / 显存预算与宿主尽力调优原语
    internal/nativemode/dwrender     — 从 sessionoverlay 提取的公开软件 Direct2D/DirectWrite 渲染原语
    internal/nativemode/overlay      — 多屏零 DIB 半透背景 + 居中 DirectWrite 进度/三按钮卡片
    internal/nativemode/cleanlogin   — 绑定 SID/TTL 的一次性重登启动器与 Win11 FSE 分层探测
  Tier 2（域编排）：
    internal/nativemode/supervisor   — 状态机、双运行时适配器、FirstFrameGate、IPC 鉴权与 Watchdog 协调
  Tier 4（独立对等入口，零 Wails/WebView2 依赖）：
    cmd/reims-native-agent           — 轻量监督进程 + 内置 --watchdog-broker 独立常驻角色
```

渲染、焦点与热键复用要点如下。

- 软件渲染与多屏 DPI：提取 `internal/host/sessionoverlay/dwrite_windows.go` 中的私有 DirectWrite COM 封装为共享原语；`reims-native-agent` 入口启用 `SetProcessDpiAwarenessContext(PER_MONITOR_AWARE_V2)`。结合 Spike S1 实测，全屏遮罩采用「每屏一个零 DIB `SetLayeredWindowAttributes` 半透背景窗 + 居中 `560×280`（DPI 缩放）软件 DirectWrite 卡片」，实测基线 `6.62 MiB`、弹罩峰值 `18.14 MiB`、均帧 `1.10 ms`，客体运行期释放渲染资源回归 ~6–10 MiB 稳态。
- 退出卡片焦点与 TDR 重建：弹出三按钮卡片时显式取得前景激活与键盘焦点、释放退出热键修饰键、屏蔽底层客体输入、支持 `Esc` / `Tab` / `Enter` 与鼠标点击；GPU TDR 后重建软件渲染目标；取消后释放护盾并将焦点归还客体窗口。
- 多通道热键去重：组合 `internal/host/fullscreen_hotkey_windows.go`（`WH_KEYBOARD_LL`）、`RegisterHotKey` 与引擎 `input.hotkey`，经 250 ms 单调窗去重与代次核验；全部通道均失败时在进入前提供独立安全退出通道或拒绝无退出路径进入。

### 4.2 Windows Job Object 隔离与独立存活校验

参考 `internal/plugin/sidecarproc/job_windows.go` 与 `internal/plugin/sidecarproc/vmjob_windows.go` 的既有分层，确立四条不可违背的 Job 规则：

1. 独立存活前置验证：拉起独立 `Watchdog/RM Broker` 时，若当前进程位于外层 Job，必须显式申请 `CREATE_BREAKAWAY_FROM_JOB` 并在 Broker 侧通过 `IsProcessInJob` 与外层 Job 独立性探测确认其已脱离可随 Wails/Agent 销毁的外层 Job；**若系统策略禁止 breakaway 且无法证明 Broker/恢复目标可独立存活，Preflight 直接拒绝进入原生模式（Fail-Closed）**。
2. `RuntimeJob` 显式标志与成员最小化：与刻意不设销毁标志的 `internal/plugin/sidecarproc/vmjob_windows.go` 不同，`RuntimeJob` 创建后必须立即调用 `SetInformationJobObject(JobObjectExtendedLimitInformation)` 显式设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`；若设置标志失败则立即关闭句柄并中止进入。`reims-native-agent` 自身绝不加入 `RuntimeJob`；受管冷启动 VMM 与一次性辅助子进程一律以 `CREATE_SUSPENDED` 创建，仅当 `AssignProcessToJobObject(RuntimeJob)` 成功后才 `ResumeThread`（否则立即终止挂起态子进程并报错返回）；`RuntimeJob` 句柄由 Agent 唯一持有且关闭句柄继承。
3. 恢复目标与监督隔离：`Watchdog`、独立 `RM Broker`（与 Watchdog 心跳回路完全解耦，RM 阻塞绝不阻塞 Watchdog 心跳判定与桌面恢复）、原地恢复的 `explorer.exe`、重启的 Wails 主进程以及恢复的用户桌面应用均运行在 `RuntimeJob` 之外。
4. 故障强停例外严格界定：健康 Agent 的任何交互路径（含首帧超时逃生、控制面断流、挂起失败）严禁直接进入 `FaultRecovery` 触发未确认强杀，一律转入正常退出确认流；仅当 Watchdog 确认 Agent 已崩溃或挂死且无法响应软退出时，才允许进入 `FaultRecovery` 终止挂死 Agent（由此关闭 `RuntimeJob` 触发内核终止受管 VMM），此为唯一故障强停例外，须在日志与恢复提示中如实告知用户潜在未落盘数据风险，且 Watchdog 仍必须等待 VMM 进程句柄彻底退出后再释放磁盘锁与恢复宿主。

### 4.3 统一交接顺序与状态机

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Preflight: 检查 recovery_lock/旧账本 -> 关准入门闸 -> 排空在途 -> 带错全量重枚举 + 独立存活探测
    Preflight --> Failed: 存在运行中 VM / 枚举失败 / 旧恢复未完 / 预算不足 / 无法脱离外层 Job
    Preflight --> BrokerArmed: 拉起独立 Watchdog 与 RM Broker 并完成同用户 IPC 鉴权
    BrokerArmed --> JournalLocked: Agent 持 session_lock 写入 WAL 账本
    JournalLocked --> OverlayUp: 全屏零 DIB 背景 + DirectWrite 卡片就绪
    OverlayUp --> WailsDetached: 发送 HANDOFF_ACK，等待 Wails PID 彻底退出
    WailsDetached --> ReclaimHost: RM Broker 逐项执行 Tier A 或 Tier B 回收
    ReclaimHost --> RestoreHost: 回收失败、取消或 Broker 在回收期崩溃（回滚已关闭项）
    ReclaimHost --> LaunchRuntime: 重采预算，SUSPENDED 入 RuntimeJob(KILL_ON_JOB_CLOSE) 启动 VM
    LaunchRuntime --> WaitVMMExit: ready 握手前超时或失败（中止未就绪 VMM 并确认退出）
    LaunchRuntime --> WaitFirstFrame: ready 握手通过，清空旧首帧锁存，施加尽力优化，进入 FirstFrameGate
    WaitFirstFrame --> ActiveGuest: 当前 window_gen 首帧确认，释放渲染表面并撤罩
    WaitFirstFrame --> PreFrameEscape: 健康 Agent 首帧超时逃生或控制面断流（VMM 仍存活）
    WaitFirstFrame --> WaitVMMExit: 启动期 VMM 自行退出或崩溃
    PreFrameEscape --> WaitFirstFrame: 用户选择继续等待或按 Esc（绝不绕过首帧门控进入 ActiveGuest）
    PreFrameEscape --> ShuttingDown: 用户选择优雅退出（原子占用单次 ACPI）
    PreFrameEscape --> ForceStopping: 控制面已断流且用户按当前 session_gen 显式确认强停
    PreFrameEscape --> WaitVMMExit: 等待期间客体自行退出
    ActiveGuest --> LaunchRuntime: 客体主动重启（退出码 10，新建进程与代次）
    ActiveGuest --> ExitPrompt: 触发去重后的退出热键，或运行期控制面断流（VMM 仍存活）
    ActiveGuest --> WaitVMMExit: 客体自行关机退出
    ExitPrompt --> ActiveGuest: 取消或按 Esc（归还焦点）
    ExitPrompt --> WaitVMMExit: 退出卡片打开期间客体自行退出
    ExitPrompt --> ShuttingDown: 点击退出（原子占用单次 ACPI，记录 acpiClaimedForGen）
    ExitPrompt --> Suspending: 点击挂起（经能力与空间双门控）
    ShuttingDown --> PreFrameEscape: 首帧未通过且 ACPI 超时或 indeterminate（返回首帧前逃生，禁止进入 ExitPrompt/ActiveGuest）
    ShuttingDown --> ExitPrompt: 首帧已通过且 ACPI 超时或 indeterminate（未强杀；返回后仅继续等待或确认强停）
    ShuttingDown --> ForceStopping: 用户按当前 session_gen 显式确认强停
    ShuttingDown --> WaitVMMExit: 客体响应 ACPI 退出
    ForceStopping --> WaitVMMExit: 锁内校验代次并发送 force/Kill
    Suspending --> WaitVMMExit: 快照原子提交完成
    Suspending --> ExitPrompt: 挂起失败（VMM 仍存活，报错返回；若结果未知先核验进程与锁）
    WaitVMMExit --> RestoreHost: 确认 VMM 进程完全退出并释放磁盘锁
    FaultRecovery --> WaitVMMExit: 仅限 Watchdog 确认 Agent 崩溃/挂死后终止 Agent 并等待 VMM 退出
    RestoreHost --> RelaunchWails: 恢复桌面交互 -> 逐项 WAL 幂等恢复应用与属性 -> 拉起 Wails
    RelaunchWails --> Completed: 校验恢复完成，清理账本并释放锁
    Failed --> [*]
    Completed --> [*]
```

补充约束：`LaunchRuntime` 阶段在控制面 `ready` 握手完成之前若发生超时或管道断裂（对照 `internal/linux/vmmdriver/control.go` 启动握手语义，此时客体尚未进入正常运行态），允许中止该未就绪 VMM 进程并经 `WaitVMMExit` 确认进程完全退出后转入 `RestoreHost`；一旦越过 `ready` 进入 `WaitFirstFrame`，任何健康 Agent 侧的逃生均经 `PreFrameEscape`（继续等待只回 `WaitFirstFrame`，绝不绕过首帧门控直达 `ActiveGuest`；退出须经优雅关机或显式确认强停）。

### 4.4 双锁故障接管、IPC 鉴权与 Watchdog 自愈降级

- 双锁无死锁接管顺序：`session_lock` 由活跃 Agent 持有，`recovery_lock` 由当前恢复执行者持有；两者均基于操作系统文件锁，进程终止时由内核自动释放。当 Watchdog 判定 Agent 在任意阶段（包括 Agent 自身已持 `recovery_lock` 的 `RestoreHost` 阶段）挂死（心跳或 `SendMessageTimeoutW` 连续超时 5 秒，或单阶段硬超时）时，严格按以下无死锁顺序接管：
  1. 向 Agent 发送 1 秒软退出信号；若仍无响应，**先终止挂死 Agent 进程并等待其原始 OS 进程句柄退出（`WaitForSingleObject`）**——此步骤保证内核自动销毁其 UI 线程遮罩窗口（遵守 Win32 `DestroyWindow` 同线程限制）并强制释放 Agent 持有的 `session_lock` 与可能持有的 `recovery_lock`，彻底消除死锁。
  2. 确认 Agent 彻底退出后，Watchdog 再获取 `recovery_lock`（排斥并发 Wails/登录自愈）：仅更新 `recovery_owner`，并在首次进入恢复（`recovery_started_at == 0`）时一次性持久化不可变的 `recovery_started_at`（后续任意恢复所有者接管严禁覆盖该时间戳）。
  3. Watchdog 按账本中的 `(vmm_pid, create_time_100ns)` 核验并等待 VMM 进程真正退出。
  4. 按优先级顺序执行恢复：先恢复桌面可交互（仅当 `shell_was_explorer == true` 且外壳缺失时拉起 `explorer.exe`）-> 再逐项 WAL 恢复已关闭应用与宿主属性 -> 最后按受信任安装路径拉起 Wails（有限重试，失败不阻塞桌面可用）。
- Watchdog 与 RM Broker 全阶段解耦及无响应/崩溃降级：Watchdog 心跳监控与桌面恢复回路绝不直接执行阻塞的 `RmShutdown`/`RmRestart`，RM Broker 运行在独立进程或严格非阻塞隔离工作线程中，确保 RM 阻塞永不阻塞 Watchdog 心跳判定与桌面恢复。按阶段降级如下：
  1. `ReclaimHost` 阶段 Broker 崩溃或阻塞超时：Agent 立即中止进入，按已落盘逐项 WAL 回滚已关闭应用并恢复 Wails。
  2. `ActiveGuest` 阶段 Broker 崩溃或心跳/IPC 探活连续超时无响应：Agent 立即标记 `broker_lost = true`（不再等待无响应 Broker），退出时直接抢占 `recovery_lock` 接管桌面与 Tier B 清单恢复。
  3. `RestoreHost` 阶段 Broker 崩溃或阻塞超时：Watchdog（或健康 Agent）在有界超时后直接绕过 RM，优先确保桌面可交互，再降级执行 Tier B 授权清单重开与 Wails 重启。
  4. Agent 与 Watchdog 同时意外死亡：下次 Wails 启动或用户登录由自愈入口抢占 `recovery_lock` 幂等完成收尾，且任何新会话准入在旧恢复未闭合前一律被拒绝。
- 同用户 IPC 安全：命名管道绑定显式 SDDL（仅当前用户 SID 与 SYSTEM）及 `PIPE_REJECT_REMOTE_CLIENTS`，握手票据 256-bit 随机、30 秒 TTL、单次消费，服务端校验对端 PID 与进程令牌 SID；账本绝不存储可供无校验执行的任意 `exe`/`args`。

## 5. 宿主资源治理（安全阶梯与实证降级）

### 5.1 双层优雅回收架构（RM Broker Tier A + `WM_CLOSE` Tier B）

结合微软 Restart Manager 规范（`RmRestart` 仅允许由调用 `RmStartSession` 的主进程调用）与实测（部分安全软件 HIPS 拦截未签名进程写 `HKCU\Software\Microsoft\RestartManager` 返回 `ERROR_WRITE_FAULT 29`），设计 Broker 双层架构：

| 层级 | 所有权与进入条件 | 安全守卫与失败处理 |
| --- | --- | --- |
| Tier A（主路径：RM Broker） | 独立存活至恢复结束的 Broker 进程持有 `RmStartSession` 主会话句柄，Agent 经同用户 IPC 驱动 | 用 `(PID, ProcessCreateTime)` 构造 `RM_UNIQUE_PROCESS`；调用 `RmGetList` 核验以下全部条件：1) `RM_REBOOT_REASON == 0`；2) `bRestartable != 0`；3) `TSSessionId == currentTSSessionId`；4) 进程完整性级别不高于当前用户且未命中系统/安全/输入法黑名单。任一条件不满足则剔除出 RM 批次或提示用户跳过。默认优先 `RmShutdownOnlyRegistered` 且绝不传 `RmForceShutdown`；处理部分关闭、用户中途取消与重新枚举——遵循微软规范，即使 `RmShutdown` 部分失败或被取消，Broker 仍必须对已关闭应用调用 `RmRestart` 再 `RmEndSession` |
| Tier B（安全降级：优雅 `WM_CLOSE` + 显式授权清单重开） | 当 `RmStartSession` 返回 `29`/`5`/`353` 失败，或用户勾选应用不满足 RM `bRestartable` 时自动降级 | 仅处理同用户非提权应用，记录受用户预先授权的可执行路径/快捷方式标识（绝不盲目重放含敏感令牌的完整命令行）；逐窗口发送标准 `WM_CLOSE` 并等待 6 秒宽限，被未保存弹窗阻塞则标记 `skipped_unsaved` 绝不强杀；恢复期按逐项 WAL 状态重开并诚实提示无法保证还原未保存上下文（Spike S2-B 实测：256 MiB GUI `28.32 ms` 退出，系统 `PhysicalAvailable +166.9 MiB`、`CommitTotal` 释放 `+299.8 MiB`，`99.53 ms` 重开） |

两层路径共享强制不可绕过黑名单：`csrss`、`dwm`、`winlogon`、`lsass`、`services`、`smss`、`explorer`、安全软件/EDR、输入法、音视频/网络驱动助手、Agent、Broker/Watchdog 与目标 VMM。默认路径严禁调用 `NtSuspendProcess`。

### 5.2 双约束内存与显存预算模型（单位统一为 MiB）

`internal/host/host_windows.go` 中的 `probeCommitGB` 已包含 `PagingFileGrowthGB`，预算器严格区分即时值与扩展值，所有字节数统一除以 `1048576`（`2^20`）折算为 MiB 后参与饱和减法：

```text
单位换算与饱和减法（全部量纲为 MiB，sat_sub(a, b) = max(0, a - b)）：
  PhysAvail_now_MiB  = (GetPerformanceInfo().PhysicalAvailable * PageSize) / 1048576
  CommitFree_now_MiB = ((CommitLimit - CommitTotal) * PageSize) / 1048576
  PagefileGrowth_MiB = PagingFileGrowthGB(probePagingFiles()) * 1024
  CommitFree_max_MiB = CommitFree_now_MiB + PagefileGrowth_MiB   // 绝不与 Report.CommitAvailGB 叠加
  RuntimeOverhead    = VMMOverhead(1024) + GraphicsPoolOverhead_MiB + OverlayPeak(32)
  HostReservePhys    = 1536
  HostReserveCommit  = 1536

  SafeGuestPhys_MiB   = sat_sub(PhysAvail_now_MiB,  HostReservePhys   + RuntimeOverhead)
  SafeGuestCommit_MiB = sat_sub(CommitFree_max_MiB, HostReserveCommit + RuntimeOverhead)
  SafeGuestRAM_MiB    = min(SafeGuestPhys_MiB, SafeGuestCommit_MiB)
```

- 基础采样失败降级：若 `GetPerformanceInfo` 失败则回退 `GlobalMemoryStatusEx`；若分页文件探测失败则 `PagefileGrowth_MiB = 0`；若两者均失败则标记预算为 `unknown`（要求用户显式确认继续或取消，绝不以 0 误放行或静默崩溃）。
- 回收后重采与显存口径：宿主资源回收完成后必须重新采样再决定是否启动 VM；显存预算由实际渲染进程按 GPU、堆类型与时间戳上报 `VK_EXT_memory_budget`，区分独显（扣除宿主 DWM 保留 384 MiB）与 UMA/共享堆（不与系统物理内存重复扣减），扩展不可用或数据过期时标记 `unknown` 作参考提示。
- 尽力优化（Best-Effort）：`SetProcessInformation(ProcessMemoryPriority = 5)` 设为正常等级以防降权（不等同于锁页）；EcoQoS 遵循 `internal/vmstart/affinity.go` 用户设置；P-Core / Non-LPE 复用 `internal/vmstart/affinity.go`；`FILE_ATTRIBUTE_NOT_CONTENT_INDEXED` 仅作用于受控 VM 独占目录并记录原属性以便恢复。

### 5.3 可选洁净登录态与 Win11 24H2+ FSE 分层探测

- 区分普通重登与洁净会话：一次性登录启动标记绑定当前用户 SID、短 TTL（10 分钟）、首行原子消费、注销取消撤销与创建失败回滚；绝不篡改 `Winlogon\Shell` / `Userinit`，绝不存明文密码。
- Windows 11 24H2+ Xbox FSE 五层探测：OS 版本与 GamingExperience API -> 硬件支持位 -> 用户全局启用状态 -> 已注册应用包扩展 -> 授权能力校验；退出时保留原 Home-App 选择。

## 6. 逐项 WAL 恢复账本、幂等核验与故障注入矩阵

`<dataRoot>/native-mode/session-journal.json` 记录 Windows 终端服务会话号 `ts_session_id`、业务 `session_id`、用户 SID、登录会话 LUID、启动代次、逐应用状态机与逐属性修改前后值。每一项可变条目（应用关闭/恢复、目录索引属性、一次性标记）均严格遵循五态 WAL 生命周期：`intent_pending -> mutating -> committed -> restore_pending -> restored`（以及终态 `skipped_unsaved` / `failed`）。

在任意指令点发生崩溃时，恢复执行者严格按以下逐项核验规则实现幂等自愈：

- 应用条目处于 `mutating`（正在关闭）：通过记录的 `(pid, create_time_100ns)` 核验原进程是否仍存活；若已退出则视为 `committed` 并转入 `restore_pending`，若仍存活则无需重开直接标为 `restored`。
- 应用条目处于 `restore_pending`（正在或即将重开）：为覆盖「进程已拉起但新 PID 尚未落盘前崩溃」及跨恢复所有者接管窗口，重开前先扫描当前用户（同 `ts_session_id` 与同 SID）中经 `GetProcessTimes` 确认创建时间不早于不可变 `recovery_started_at` 且规范化完整镜像路径匹配（`QueryFullProcessImageNameW`）的新进程实例；若已存在匹配新实例则直接登记并标为 `restored` 避免重复拉起，否则拉起一次并落盘 `restored` 或 `failed`。
- 目录索引属性条目处于 `mutating`、`committed` 或 `restore_pending`：统一实时读取当前文件属性，若与原值 `had_not_indexed` 不一致则幂等还原，完成后写入 `restored`。
- 一次性登录标记统一采用相同五态生命周期（`intent_pending -> mutating -> committed -> restore_pending -> restored`，其中 `restored` 表示已原子删除撤销）：处于任意非 `restored` 状态均无条件幂等删除并写盘 `restored`。

```json
{
  "schema": 2,
  "session_id": "nm-20261229-001",
  "ts_session_id": 1,
  "user_sid": "S-1-5-21-...",
  "logon_luid": "0x000000000004a21f",
  "boot_generation": 1735459200,
  "state": "active_guest",
  "recovery_owner": "",
  "recovery_started_at": 0,
  "agent": { "pid": 12340, "create_time_100ns": 133799040000000000 },
  "watchdog": { "pid": 12344, "create_time_100ns": 133799040010000000 },
  "rm_broker": { "pid": 12348, "create_time_100ns": 133799040020000000 },
  "vm": { "driver_id": "reims.driver.linux-vmm", "name": "ubuntu-dev", "session_gen": 3, "vmm_pid": 14560, "create_time_100ns": 133799040050000000 },
  "reclaim": {
    "tier": "tier_a_rm",
    "apps": [
      { "pid": 4312, "create_time_100ns": 133798000000000000, "image_path": "<program_files>/Google/Chrome/Application/chrome.exe", "restartable": true, "phase": "committed" }
    ]
  },
  "host_mutations": {
    "shell_was_explorer": true,
    "index_attrs": [
      { "path": "<vmDir>", "had_not_indexed": false, "phase": "committed" }
    ],
    "one_shot_token_id": "",
    "one_shot_phase": "restored"
  }
}
```

| 场景 | 必须满足的验收结果 |
| --- | --- |
| 存在运行中或正在握手的 Linux/Android 托管 VM | 准入门闸阻止并发启动，重枚举发现活动/未知状态后拒绝进入，0 误杀 |
| 外层 Job 禁止 breakaway | 独立存活探测失败，Preflight 拒绝进入，无黑屏风险 |
| Agent 在交接/回收/属性修改任意边界崩溃 | Watchdog 抢占 `recovery_lock`，按逐项 WAL 幂等恢复，仅一个恢复所有者 |
| Agent UI 死锁、RM 阻塞、Watchdog 崩溃或 Wails 重启失败 | 桌面可交互第一优先恢复，不依赖 RM 或 Wails 成功，不破坏非 Explorer 外壳 |
| 关闭 `RuntimeJob` 且 Agent 正常或异常退出 | Broker/Watchdog、Explorer、Wails 与已恢复应用全部存活 |
| RM 被 HIPS 拦截（`29`/`5`）、部分关闭失败或应用未注册重启 | 部分失败仍尝试 `RmRestart`，不支持或被拒时干净降级至 Tier B 或跳过 |
| 旧版引擎、未知事件、窗口重建、首帧早于订阅、断流 | 窗口重建清空旧代次锁存，启发式明确标注，超时可逃生 |
| ACPI 超时、RPC 写阻塞、客体自行退出、退出码 `10` 重启 | 三态写入防重复 ACPI，锁内按 `expectedSessionGen` 强停，退出码 `10` 重走 `LaunchRuntime` |
| `Ctrl+Alt+Del` / UAC / 锁屏 / GPU TDR | 修饰键复位无卡键，TDR 重建软件渲染目标，热键多通道去重生效 |

## 7. Linux 宿主零重启原生模式对等设计

Linux x64 宿主复用同一状态机与交互契约：

- 会话与 seat 授权：通过 `systemd-logind` 建立有效 seat/VT 会话并验证 DRM master 与输入设备访问就绪后再拉起外部 `cage`（MIT）或 `gamescope`（BSD-2）；VT 切换或授权失败时立即回退原桌面。
- 安全 cgroup v2 作用域隔离：严禁冻结整个 `app.slice`；先将监督进程、Watchdog、合成器与 VMM 迁入独立非冻结用户作用域，再逐个冻结经检查的应用 scope，等待 `cgroup.events` 确认 `frozen 1` 并记录原冻结状态；无法确认恢复链路位于冻结子树之外时跳过冻结，严禁触碰 `session.slice`、PipeWire、BlueZ、D-Bus 与 `logind`。
- 退出热键与自愈：由 `vmm-host` Linux 窗口或 `reims-vgpu-window` 上报 `input.hotkey`；Watchdog 驻留未冻结作用域，在崩溃时逐个解冻本会话冻结的应用 scope 并切回原 VT。

## 8. 跨仓引擎侧控制面契约与三运行时启动矩阵

| 运行时 | 平台、子命令与最低协议 | 控制传输 | 启动前能力与制品指纹探测 | 缺失恢复能力策略（三端统一） |
| --- | --- | --- | --- | --- |
| `reims-vmm`（Windows） | Windows x64 `reims-vmm boot`，Control Plane `>= 1` | `stdio` 或 `pipe:\\.\pipe\<name>` | 运行时 manifest 版本 + SHA-256 指纹 + 独立 probe | 缺失 `vm.load_state` 能力或指纹不匹配时，一律拒绝恢复已挂起实例并提示冷启动；缺失新 CLI 标志时不传 |
| `reims-vmm`（Linux KVM） | Linux x64 `reims-vmm run`，Control Plane `>= 1`（待验证） | `unix:<path>` | 运行时 manifest 版本 + SHA-256 指纹 + 独立 probe | 同等拒绝恢复缺失 `vm.load_state` 的已挂起实例；不从 Windows `boot` 推导参数 |
| 便携 QEMU | Windows WHPX / Linux KVM，既有 QMP | QMP（TCP / Unix Socket） | 运行时 manifest 版本 + SHA-256 指纹 + 既有能力位 | 同等拒绝恢复缺失 `CapSuspend` / 迁移能力或指纹不匹配的已挂起实例，遵循 `internal/qmp/migrate.go` |

`reims-vmm` Control Plane v1 JSON Lines 示例（单行请求上限 64 KiB，保留 `hello` 既有 `protocol`/`version`/`pid` 字段，事件携带 `window_gen`）：

```json
{"id":1,"method":"hello","params":{"protocol":1}}
{"id":1,"result":{"protocol":1,"version":"0.1.0","pid":14560,"capabilities":["display.first_frame","display.window_state","input.hotkey","vm.load_state","memory.priority_high"]}}
{"event":"display.window_state","window_gen":1,"window_created":true,"fullscreen":true,"hwnd":197124}
{"event":"display.first_frame","window_gen":1,"width":1920,"height":1080,"frame_count":1,"window_created":true,"fullscreen_presented":true}
{"id":12,"method":"display.info"}
{"id":12,"result":{"window_gen":1,"width":1920,"height":1080,"active":true,"frame_count":42,"window_created":true,"fullscreen":true,"hwnd":197124}}
{"event":"input.hotkey","action":"native_exit_menu","hotkey":"Ctrl+Shift+F"}
```

## 9. 已完成的 Spike 实测基线（Windows 10 x64）

测试环境：Windows 10 x64（独显 + 核显双屏，启用第三方 HIPS 安全防护）；其余未测场景与 Linux/Win11 平台均保持「待验证」。

| Spike | 实测结论 | 对架构的直接修正 |
| --- | --- | --- |
| S1（多屏 DPI + 软件 DirectWrite 遮罩） | 启用 `PER_MONITOR_AWARE_V2` 后识别 高分高刷主屏（144 DPI）+ 1080p 副屏（96 DPI）；零 DIB 背景 + `560×280` DirectWrite 卡片基线 `6.62 MiB`、弹罩峰值 `18.14 MiB`、首帧 `35.00 ms`、均帧 `1.10 ms`，`DisplayModeChanged=false`，`RegisterHotKey` 与 `WH_KEYBOARD_LL` 共存 | 固化双层背景+卡片架构并在客体运行期释放渲染资源 |
| S2（RM Tier A 与 `WM_CLOSE` Tier B） | 第三方 HIPS 下未签名 `RmStartSession` 返回 `ERROR_WRITE_FAULT (29)`（`RegCreateKeyEx` 被拒 `5`）；Tier B `WM_CLOSE` 关闭 256 MiB GUI 耗时 `28.32 ms`，系统 `PhysicalAvailable +166.9 MiB`、`CommitTotal` 释放 `+299.8 MiB`，`99.53 ms` 重开 | 确立独立 RM Broker（Tier A）+ 优雅 `WM_CLOSE` 清单重开（Tier B）双层架构 |
| S3（Watchdog + Job Object + 宿主调优） | 强杀模拟代理后 Watchdog `14.00 ms` 完成恢复（`wake_ms = 7.00 ms`），`child_alive=false`、`overlay_alive=false`；`ProcessMemoryPriority=5` 与 `FILE_ATTRIBUTE_NOT_CONTENT_INDEXED` 均实测成功 | 验证 20 ms 级崩溃自愈与调优原语在 Windows 10 x64 上的可用性 |
