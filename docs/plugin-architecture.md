# 插件系统架构（Plugin Architecture）

> 状态：**核心内核、内置扩展、主题引擎、Sidecar 托管与 CLI/GUI 管理已落地**；市场远端索引与 L2 脚本层按需迭代。
> 关联文档：[`architecture.md`](architecture.md) · [`design-guidelines.md`](design-guidelines.md) · [`portable-runtime-spec.md`](portable-runtime-spec.md)

---

## 1. 目标、约束与非目标

### 1.1 目标插件类型

| 类型 | 典型形态 |
| :--- | :--- |
| **主题与美化** | 宿主**不提供主题包，只提供主题扩展接口**；接口须能承载多套配色、字体、部件级样式、状态驱动装饰与交互增强并存的复杂主题（以 DSH 主题 dsh-claude-style 为参照） |
| **运行时** | 自定义构建或镜像源的 `reims-vgpu` 运行时、上游 QEMU/OVMF 等其他运行时种类 |
| **非 macOS 虚拟机** | 以 Linux 虚拟机为代表的客体平台驱动，复用体检、内存预检、绑核、QMP、任务与托盘能力 |
| **Hook 与自动化** | 体检、建机、启停前后的拦截与观察；自定义命令；排障采集器；宿主侧桥接与兼容补偿 |

### 1.2 硬约束

| 约束 | 要求 |
| :--- | :--- |
| **第三方代码不进主进程** | 除编译期内置扩展外，任何插件代码都不在 `reims-go.exe` 进程内执行；插件崩溃、死循环或内存失控不得拖垮主窗口与运行中的 VM |
| **零外部运行时依赖** | 用户无需安装 Node.js / Bun / Python / MSYS2 即可使用任一官方插件层级 |
| **数据目录隔离** | 插件包、私有数据、日志与第三方运行时全部位于 `<DataRoot>` 下 |
| **许可证防火墙** | Apache-2.0 本体与 GPL/LGPL 组件只经独立子进程 + 协议通信协作，禁止静态链接或进程内耦合 |
| **配置写入铁律** | 对 `reims-ctl` 管理的 VM，插件只能提交「意图」，由宿主统一经 `reims-ctl set` 落盘，严禁直改 `vm.toml` |
| **人工确认红线** | UAC 提权、重启 Windows、macOS 图形安装向导等不提供任何插件权限，插件只能请求宿主弹出确认 |
| **敏感字段零外泄** | 序列号、MLB、UUID、ROM、MAC 不进入任何插件可读的数据面；插件贡献的排障内容必经宿主脱敏 |
| **GUI 与 CLI 同源** | 插件管理、驱动路由、Hook 管线位于 `internal/`，桌面与 `reims-go <subcommand>` 行为一致 |

### 1.3 非目标

- 不采用 Go 原生 `plugin` 包（不支持 Windows，且强耦合编译器与依赖版本），不进程内加载第三方 DLL。
- 不把核心拆成「万物皆插件」的全动态微内核：体检、单实例托盘、Wails 窗口与 CLI 路由保持静态编译。
- 不用插件、DLL 注入或 API Hook 替代上游引擎补丁（见 §5.5）。
- 不发布官方主题插件包：除内置浅色/深色外不提供任何主题，但完整保留主题扩展接口（§5.1）。
- 不托管、不分发任何 Apple 专有文件；插件市场拒收此类包。

---

## 2. 参考系统与取舍

| 维度 | Magpie（Go 宿主 + Bun 插件宿主） | DSH（Cordis「万物皆插件」） | Reims-Go 取舍 |
| :--- | :--- | :--- | :--- |
| 内核 | 编译期内置插件注册表（`Requires/Provides/Apply/OnDispose`）+ 社区插件管理器，两者在扩展点交汇 | 极小 DI 内核，所有功能皆插件，依赖就绪自动激活、缺失级联卸载 | 取 Magpie 的**单注册表、两种来源**；取 DSH 的**可逆副作用**与依赖驱动激活；不做全动态微内核 |
| 执行隔离 | 按能力分层：进程内 JS（µs 级热路径，无 I/O，严格时限）/ 共享 Bun 子进程 / 沙箱 iframe | 全部进程内同权限，`node:vm` 与同源 iframe 明确声明非安全边界 | Reims-Go **无微秒级热路径**，进程内脚本收益不足以抵消风险 → 所有插件代码进程外执行，且**每插件独立进程** |
| 失败策略 | 每个扩展点显式 fail-open / fail-closed | 可选插件失败继续、必需清单失败退出；UI 单元格错误边界 | 扩展点契约中写明分发模式与失败策略 |
| UI | `sandbox=allow-scripts` iframe + `connect-src 'none'` + bridge + 服务端二次校验 + 主题变量 | 类型化 Slot（声明即占有）+ 主题令牌 + SVG 校验；共享 React 实例随宿主升级易碎 | 声明式贡献由宿主原生渲染为主；iframe 面板为逃生舱；不共享前端依赖 |
| 分发 | npm/git/本地 + 带 sha512 的兜底分发分支；远端索引 + 内嵌副本 | 事务安装（快照回滚、包名版本核对、下载前兼容预检）、安全模式恢复；无签名 | 事务安装 + 下载前预检 + SHA-256 + 签名分级 + 远端索引与内嵌兜底 |
| 已知教训 | Windows 上包管理器并发写丢失；孤儿进程（需按进程树终止）；`Origin: null` 绕过 CORS；空列表保存抹掉全部插件；嵌入引擎无内存上限 | 进程内插件一个未捕获异常拖垮宿主；整段配置替换难用 | 不引入包管理器；Job Object；严格 Origin 校验；状态文件「读失败即报错」；内存上限靠进程级限制 |

---

## 3. 总体架构

### 3.1 一个注册表 + 分层执行

```mermaid
flowchart TB
    subgraph Exe["reims-go.exe（可信核心）"]
        Reg["扩展点注册表\n依赖解析 · 可逆副作用 · Reconcile"]
        Builtin["内置扩展（编译期注册）\n核心：默认主题\n可选：macOS 客体驱动 · 宿客桥接 · 剪贴板 · 输入服务 · reims-vgpu 运行时种类"]
        Mgr["插件管理器\n清单校验 · 事务安装 · 状态 · 安全模式"]
        Broker["Host API 代理\n权限校验 · 脱敏 · 限流 · 审计"]
        Sup["进程监管器\nJob Object · 重启退避 · 健康检查"]
        Asset["插件资源路由\nCSP · 路径校验 · Origin 校验"]
    end
    subgraph L1["L1 声明层（纯数据）"]
        D1["主题 · 图标 · 语言 · VM 模板 · 运行时源 · 规则 Hook"]
    end
    subgraph RT["运行时包（原生二进制）"]
        R1["仅由驱动以子进程调用"]
    end
    subgraph L2["L2 脚本宿主（预留）"]
        S1["reims-go 隐藏子命令进程\n内嵌 JS 引擎 · 进程级内存/CPU 上限"]
    end
    subgraph L3["L3 Sidecar（任意语言 exe）"]
        X1["Linux 驱动 · 代码 Hook · 命令 · 排障采集"]
    end
    subgraph L4["L4 UI"]
        U1["声明式贡献（原生渲染）· 沙箱 iframe 面板（后置）"]
    end
    Builtin --> Reg
    Mgr --> Reg
    L1 --> Mgr
    RT --> Mgr
    L2 & L3 <-->|"JSON-RPC 2.0 / stdio"| Sup --> Broker --> Reg
    L4 <-->|"bridge"| Asset --> Broker
```

| 层 | 执行机制 | 隔离 | 宿主可强制的约束 | 典型插件 |
| :--- | :--- | :--- | :--- | :--- |
| **Builtin** | Go 代码，编译期注册到同一注册表 | 可信 | 全部 | reims 驱动、宿客桥接、兼容补偿、默认主题 |
| **L1 声明层** | JSON + 静态资源，由宿主解析 | 无代码 | 全部（Schema 白名单） | 主题、图标、语言、VM 模板、运行时源、规则 Hook |
| **运行时包** | 原生二进制，**只被驱动以子进程调用**，自身不注册扩展点 | 进程级 | 来源、哈希、签名 | `reims-vgpu` 变体、Linux 用 QEMU/OVMF |
| **L2 脚本宿主（预留）** | 由 `reims-go.exe` 以隐藏子命令拉起的独立进程，内嵌纯 Go JS 引擎运行单文件脚本；无文件/网络能力，仅宿主注入的 API | 进程级 + 引擎沙箱 | 全部；Job Object 限制内存与 CPU | 轻量 Hook、体检规则、日志告警 |
| **L3 Sidecar** | 独立 exe，每插件一个进程，双向 JSON-RPC 2.0 | 进程级；**OS 权限等同当前用户** | 仅 Host API 访问面 | Linux 驱动、代码 Hook、CLI 命令、排障采集 |
| **L4 UI** | 声明式贡献由宿主原生组件渲染；复杂交互用沙箱 iframe | 强 | 全部 | 驱动专属表单、菜单项、状态卡片、自定义面板 |

**L2 的定位**：Hook 发生在秒级的 VM 生命周期上，没有 Magpie 那样的微秒级热路径，因此不把脚本引擎嵌入主进程。若出现「低信任 + 需要逻辑」的刚需，复用同一个 `reims-go.exe` 以隐藏子命令拉起脚本宿主进程：既不增加分发物、不要求用户装运行时，又获得进程级崩溃隔离与 Job Object 内存上限（纯 Go JS 引擎本身没有堆上限）。在此之前，L1 规则 Hook 与 L3 Sidecar 覆盖需求。

**多合一包**：一个插件可在 `contributes` 中同时声明多种能力，例如 Linux 插件同时提供 L3 驱动、运行时源、规则 Hook 与创建向导 Schema。

### 3.2 内置功能先插件化

扩展点先由内置功能使用一遍再对外开放。内置功能分两类，判断标准是用户关掉它之后，是「少了一项功能」还是「已有功能坏掉」：

- **核心** `builtin.core`：只保留客体无关的默认主题（主题 id 为 `builtin.theme.default`）。它是**系统插件**：始终启用，不能停用或卸载，不出现在插件页与 `plugin list` 中（按 ID 查询仍可见），不参与「使用中」检查。
- **macOS 客体插件** `builtin.guest.macos`：注册代码位于 `internal/macos/guest`，静态声明 reims 驱动（驱动 id 仍为 `builtin.driver.reims-macos`）、宿主体检、启动准备、WHPX 降级、Win10 冷重启和安装引导。它是可停用插件，过渡期默认启用以保留升级行为；有 VM 运行时不能停用，停用后宿主内的 macOS 原生页面与流程（创建、设置、Guest Tools 挂载、安装与恢复等）一并拒绝执行，直到重新启用。安装引导保留独立应用级开关。启动准备暂经 `vm.beforeStart`，下一步改由驱动自己执行，见 [guest-plugin-migration.md](guest-plugin-migration.md) 步骤 2。
- **可选内置扩展**：Guest Tools 传输服务、剪贴板互通、宿主输入服务、虚拟机窗口安装引导。经同一注册表注册、可独立启停、停用后零残留，停用即真正停止（不被其他调用方重新拉起）。首批示例为默认开启的剪贴板互通（见 §5.4）。

旧版曾把 macOS 驱动、兼容补偿、安装引导与准备步骤拆成多个内置插件。数据布局 v2 的迁移删除这些旧 ID 的记录：显式设置与旧安装引导启停状态转入 `builtin.guest.macos`，参数账本中已知 macOS 条目也转给该插件；无关插件与宿主参数保持原所有者。

---

## 4. 内核机制

### 4.1 注册表与可逆副作用

- 每个已启用插件（含内置）拥有一个作用域，所有注册行为（提供服务、贡献扩展点、订阅事件、后台服务、Win32 钩子、QMP 监视）都登记一个释放函数；停用、卸载或升级时**逆序释放**，激活中途失败则回滚已登记项。
- 插件声明 `requires` / `provides`（服务名 + 版本范围）。Reconcile 先关后开：先释放不再需要的插件及依赖其服务的插件，再按依赖求不动点激活。状态为 `off / pending / active / degraded / failed`。
- **使用中不可移除**：仍有 VM 归属的驱动不可卸载，仍被 VM 使用的运行时不可删除；使用情况查询失败按「使用中」处理。
- **运行中不可停用**：驱动的 VM 只要有一台处于停止、挂起或损坏以外的状态，就不能停用其插件；状态查询失败同样拒绝。VM 都已停止或挂起时可以停用：VM 文件与挂起状态保留，显示为「驱动不可用」，不能启动、恢复或修改，重新启用后恢复。插件页停用这类插件前先弹窗说明。
- 内置扩展通过 `pluginApi` 版本做兼容检查；激活 panic 转为 `failed` 并回滚。

### 4.2 扩展点目录

| 扩展点 | 来源层 | 基数 | 失败策略 |
| :--- | :--- | :--- | :--- |
| `themes`（令牌、配色方案、字体、图标、背景、提示音、样式表、状态装饰） | Builtin · L1 | 按 id，同一时刻仅一个主题包生效 | 回退内置默认主题 |
| `uiScripts`（交互主题脚本） | 主窗口受信任脚本 | 随所属主题包 | 单个功能出错只停用该功能；整体失败回退到无脚本的主题 |
| `locales`（声明式语言包：分域 `files`、可选包内 `.woff2` 字体、`pluginOverrides` 跨插件翻译覆盖） | Builtin · L1（纯 JSON + WOFF2，免高危权限） | 按 BCP-47 语种与信任等级合并，覆盖 GUI、Win32 浮层、托盘与 CLI | 缺失词条沿有界多跳 `fallback` 链回退至内置语种；单条坏模板自动回退不崩宿主 |
| `inputFilters` | Builtin · L1（仅声明式规则） | 有序列表 | 规则非法即忽略；宿主输入服务异常时卸载钩子、放行原始输入 |
| `vmTemplates` | Builtin · L1 | 列表 | 跳过非法项 |
| `runtimeSources` | Builtin · L1 | 列表 | 跳过该源，回退其他源 |
| `runtimeKinds` / `runtimes` | Builtin · 运行时包 | 按种类 | 不激活，相关 VM 提示运行时不可用 |
| `guestDrivers` | Builtin · L3 | 按 id | 该驱动的 VM 标记「驱动不可用」，其他 VM 不受影响 |
| `hooks` | Builtin · L1 · L2 · L3 | 有序列表 | 按事件模式（§4.3） |
| `commands` | Builtin · L2 · L3 | 按 id | 报错并提示 |
| `menus` / `vmCards` / `settingsPages` / `statusItems` | 声明式 | 列表，设数量上限 | 隐藏该项 |
| `panels` | L4 iframe，嵌在槽位内 | 限定槽位，限高 | 错误占位 + 重试 |
| `views` | L4 iframe，整页或标签页（§5.6） | 按位置设数量上限 | 错误页 + 重试；不影响其他视图 |
| `diagnostics` | Builtin · L3 | 列表 | 跳过；输出强制脱敏 |

UI 槽位采用「声明即占有」：插件只能向宿主槽位目录（§5.1）中的槽位贡献。目录中的每个槽位、每种视图位置都必须由宿主实际渲染，前端构建检查覆盖这一点；不能出现可以声明、界面上却不显示的位置（§6.3）。

### 4.3 Hook 事件与分发模式

分发模式与失败策略是事件契约的一部分：

| 事件 | 触发位置 | 模式 | 时限 | 失败策略 |
| :--- | :--- | :--- | :--- | :--- |
| `host.preflight` | 体检完成后 | 收集：追加优化建议/警告 | 500 ms | 丢弃该插件结果 |
| `vm.beforeCreate` | 校验通过后、创建前 | 拦截：校验错误或默认值补丁 | 2 s | 补丁丢弃、放行 |
| `vm.afterCreate` | 创建成功后 | 观察 | 异步 30 s | 只记录 |
| `vm.beforeStart` | 启动准备阶段 | 拦截：返回启动意图（§4.4） | 每插件 2 s，链路 10 s | 意图丢弃、放行；仅声明 `blocking` 且用户启用的守卫可阻断 |
| `vm.afterStart` | 拿到 PID / QMP / SSH 端口后 | 观察：注册后台监视、通知 | 异步 | 只记录 |
| `vm.beforeStop` / `vm.afterStop` / `vm.deleted` | 关机/删除前后 | 观察 | 异步 | 只记录 |
| `log.onLine` | VM 日志行进入监视器 | 观察：里程碑、告警、修复建议 | 批量投递，超时丢弃 | 背压时丢弃，绝不阻塞日志 |
| `command.invoke` | 菜单点击或 CLI 调用 | 请求/响应 | 30 s | 报错 |

同一事件的处理器按「内置 → 用户排序」执行；连续超时或异常达阈值的插件自动降级为 `degraded` 并在插件页提示原因，不阻断 VM 启停。

### 4.4 启动意图与参数归属账本

`vm.beforeStart` 处理器不能直接调用 `reims-ctl`，只能返回启动意图：

| 意图项 | 约束 |
| :--- | :--- |
| QEMU 参数片段 | 带归属（插件 id）；只允许宿主白名单内的选项族；同一选项多方设置时按优先级取一并告警 |
| 子进程环境变量 | 仅限插件命名空间前缀，或宿主白名单变量 |
| 前置检查 | 人话化的警告或阻断理由 |
| 启动后动作 | 由宿主执行的受控动作（打开端口转发、注册监视等） |

宿主合并所有意图后，对 `reims-ctl` 管理的 VM **一次**经 `reims-ctl set --extra-args` 写入，并在 VM 目录维护**参数归属账本**，记录每个片段的归属。插件停用或卸载时按账本精确剥离其片段；现有按功能各写一对合并/剥离函数的做法（离线辅助盘、Guest Tools、`kernel-irqchip=off`、Win10 冷重启 QMP 通道）统一迁到账本之上。用户在「高级」中手写的 `--extra-args` 不属于任何插件，永不被自动剥离。

---

## 5. 四类插件专项设计

### 5.1 主题与美化（宿主只提供接口）

除内置浅色/深色外，Reims-Go 不发布主题包，但主题扩展接口按能承载 dsh-claude-style 级复杂主题设计。该主题在 DSH 上的实践表明：宿主没有稳定契约时，主题只能依附带哈希的类名、自建页面观察总线与帧管线、按结构写覆盖层，宿主改版即失效，样式匹配性能也受拖累。Reims-Go 由宿主主动提供这些契约。

**UI 契约（`uiApi`，随 `pluginApi` 版本化，由前端构建生成 `ui-contract.json` 供主题作者校验）**

| 契约 | 内容 |
| :--- | :--- |
| 设计令牌 | 单一来源（令牌数据同时生成 CSS 变量与前端常量），覆盖颜色、字体排印、形状、阴影、动效时长与缓动、层级；动效档位（含系统「减少动态效果」）在一处解析为文档属性，样式与脚本读同一个值 |
| 部件 | 区域与控件挂稳定的部件类名，每个部件一个独立类名，便于浏览器按类名分桶匹配；主题选择器只允许使用部件、状态属性与令牌，不得依赖内部类名或界面文字。区域级：`rg-p-shell`、`rg-p-titlebar`、`rg-p-sidebar`、`rg-p-nav`、`rg-p-main`、`rg-p-vm-page`、`rg-p-statusbar`、`rg-p-logpanel`、`rg-p-settings` 等；控件级：`rg-p-nav-group`、`rg-p-nav-item`、`rg-p-button`、`rg-p-icon-button`、`rg-p-card`、`rg-p-badge`、`rg-p-tabs`、`rg-p-tab`、`rg-p-menu`、`rg-p-menu-item`、`rg-p-dialog`、`rg-p-toast`、`rg-p-tooltip`、`rg-p-input`、`rg-p-switch`、`rg-p-progress`、`rg-p-vm-actions`、`rg-p-plugin-view` |
| 状态属性 | 文档级只读状态：外观、动效档位、语种与书写方向、当前视图、侧栏折叠、安全模式、布局选项；逐项状态：导航项与 VM 区域带 `data-vm-state`、`data-driver`、`data-selected`、`data-busy`，按钮带 `data-variant`、`data-busy`，对话框与提示条带 `data-tone`。主题可据此为单个 VM 条目做动效，不必解析界面文字 |
| 槽位目录 | 每个槽位声明上限与可挂内容（装饰、SDK 挂载、`panels`、`menus`、`statusItems`）：`titlebar.center`、`sidebar.header`、`sidebar.footer`、`nav.item.trailing`（逐个 VM 条目）、`vm.header.trailing`、`vm.toolbar`、`vm.card`、`vm.preview.tl/tr/bl/br`、`statusbar.left`、`statusbar.right`、`empty.state`、`create.source`、`settings.plugin` |
| 图层 | 全窗口背景层 `layer.background` 与前景装饰层 `layer.overlay`：不拦截指针、不参与焦点，「减少动态效果」时停播动画；用于动态壁纸、粒子与满屏吉祥物 |
| 布局选项 | 主题清单的 `layout` 声明：侧栏位置（左/右）、侧栏形态（完整/图标窄栏/悬浮）、密度（紧凑/常规/宽松）、标题栏样式。只改摆放与尺寸，不能隐藏操作入口 |
| 图标 | 宿主公开图标名清单（如 `start`、`stop`、`settings`、`plugin`、`vm.state.running`）；主题以 `icons` 映射到包内单色 SVG，宿主按令牌着色 |

契约内的部件、状态属性、槽位、图层、布局选项、图标名与令牌的重命名或删除属于 `uiApi` 主版本变更；前端构建检查契约中的每个部件、槽位与图层都由某个组件输出（§6.3）。

**三档主题能力**

| 档位 | 能力 | 层级与信任 | 对应复杂主题的典型需求 |
| :--- | :--- | :--- | :--- |
| **令牌主题** | 配色方案集合：少量种子色 + 声明式派生规则（按浅/深外观对种子做亮度、色度、透明度偏移）生成整套表面/文字/边框色阶；用户在宿主提供的编辑器中改种子、新建/复制/重命名/删除方案。字体（包内字体或用户字体目录）、图标与品牌标记替换、背景、按事件配置的提示音 | L1，宿主校验 | 多套配色预设与方案管理、自带字体、品牌标记、提示音 |
| **样式主题** | 面向部件契约的样式表（宿主以 `@layer` 固定层叠顺序：基础 → 主题 → 用户）；声明式状态装饰（按状态表达式切换精灵图/动画帧，锚定槽位，如随 VM 启停与任务进度变化的吉祥物） | L1，宿主校验与清洗 | 窗框/侧栏/排印样式、状态动画吉祥物 |
| **交互主题** | 主窗口内运行的受信任 UI 脚本，只经宿主 UI SDK 工作 | 高信任（`ui:script`） | 滚动、折叠、悬停预览等交互增强 |

**UI SDK**（交互主题的唯一受支持接口）：

- 生命周期：主题脚本导出装载函数，所有订阅、计时器与挂载都登记释放函数；切换或停用主题时逆序拆除，单个功能抛错不影响其余功能。
- 只读状态订阅：非敏感的 VM 摘要、任务进度、当前视图、外观；不提供原始路径与敏感字段。
- 事件流：VM 状态变化（含过渡态）、任务开始/进度/结束、提示条出现、视图切换，供主题做转场动画，不必轮询状态。
- 宿主提供的页面观察总线、帧读写管线与按部件查询：主题不自建节点观察者，也不整页查询文档。
- 槽位挂载：框架无关的 DOM 挂载，不共享宿主的 React 实例，避免随宿主依赖升级断裂。按 VM 重复的槽位（`nav.item.trailing`）以 VM 引用为键挂载；全窗口图层另有专用挂载；按部件查询可取回重复部件的全部实例。
- 声明式装饰与 SDK 挂载共用同一批槽位与图层；重复槽位里的装饰按所在 VM 自身的状态匹配。
- 受限动作：仅开放非破坏性界面动作（折叠侧栏、打开设置、前置 VM 窗口等）；启停、删除、配置写入不在 SDK 中。
- 主题设置：由 `settings` Schema 定义，宿主渲染设置页。

**边界**：

- 主窗口同一 JS 环境内的脚本不是安全边界（可操作 DOM），交互主题按高信任处理：需 `ui:script` 权限与显式确认，`community` 级默认不可启用；宿主在加载主题脚本前收起 Wails 绑定的全局对象，SDK 是唯一受支持的接口。
- 样式清洗：禁止外部 `url()` 与远程 `@import`，资源只能引用包内清单中的文件；窗口拖拽区、焦点环与最小点击热区等可用性属性由宿主在更高层保留，不被主题覆盖。
- 同一时刻只启用一个主题包，切换时先停用旧主题再装载新主题；安全模式一律回到内置主题。
- 首帧前按当前主题内联令牌防闪烁；无边框窗口的标题栏由前端绘制，可随主题变化。
- 主题只改视觉与交互呈现，不改文案、信息层级与操作入口（[`design-guidelines.md`](design-guidelines.md) 的主操作与破坏性操作约束由宿主守住）。布局选项可以挪动区域、改变侧栏形态，但 VM 列表、新建、设置与插件入口始终可达。
- 主题不提供功能页面；需要自有界面的插件走 §5.6 的视图，不经 `ui:script`。
- 需要读写用户文件或常驻服务的主题，以同包 L3 Sidecar 实现。
- 开发支持：`reims-go plugin link` 链接本地目录并热重载；`reims-go plugin doctor` 校验样式只使用契约内的部件、状态属性与令牌。

### 5.2 运行时（运行时种类 + 运行时包）

- `internal/runtime` 从单一 `reims-vgpu` 泛化为**运行时种类注册表**：内置 `reims-vgpu` 种类；插件可提供新种类（如上游 QEMU + OVMF）或同种类的社区构建。
- 运行时 `manifest.json` 在 schema 2 基础上增加：`kind`；`runtime_api`（驱动依赖的命令行契约版本，含 `reims-ctl` 子命令集与输出格式）；`capabilities`（补丁与特性标识，替代按补丁名子串判断）。
- 驱动声明所需运行时种类与 `runtime_api` 范围；不兼容时禁止启动并给出人话提示。
- 存量布局 `runtimes/<commit>/` 保持不变，视为 `reims-vgpu` 种类；新种类安装到 `runtimes/<kind>/<version>/`，避免迁移存量数据。
- 复用现有下载、续传、`SHA256SUMS.txt` 强校验、原子解压与多版本切换；第三方运行时不进入官方 `stable` 通道，安装前展示来源、许可证与补丁清单，并要求提供对应源码包（GPL 义务由分发者承担，市场审核把关）。

### 5.3 非 macOS 虚拟机（客体驱动，L3）

**驱动抽象**：当前 `internal/app`、`internal/vmstart`、`internal/cli` 直接依赖 `internal/macos/reims` 的具体类型。抽象后：

| 层 | 内容 |
| :--- | :--- |
| 通用 VM 模型 | 驱动 id + 名称、状态（`stopped / running / broken` 与过渡态）、CPU / 内存 / 磁盘摘要、目录、能力位 |
| 驱动专有数据 | 不透明扩展字段 + 驱动提供的创建/设置 JSON Schema（宿主原生渲染，标注生效时机） |
| 能力位 | `snapshot`、`cow_clone`、`resize`、`qmp`、`ssh`、`guest_tools`、`affinity`、`opencore`、`recovery`、`cloud_init`、`uefi_iso` 等；UI 与 CLI 按能力位显隐操作 |
| 驱动动作 | `List / Show / ValidateCreate / Create / ValidateSet / Set / Start / Stop / Delete`，可选 `SnapshotDriver`、`CloneDriver`、`DiskDriver` 与通用 `InvokeAction`；存储调用由生命周期先解析 `VMRef`，结果使用 `driver.DiskSnapshot / DiskResizeResult / DiskCompactResult` |

- **VM 归属**：VM 目录内的标记文件 `.reims-go-driver` 记录驱动 id；无标记的存量 VM 归属 `builtin.driver.reims-macos`，并由数据迁移补写标记（[architecture.md](architecture.md) §4.7）。有标记的 VM 在其驱动缺席时仍以「驱动不可用」列出。驱动迁到另一个插件、id 随之改变时（市场插件不能使用 `builtin.` 前缀），在 `driver.RenamedDriverIDs` 登记旧 id 到新 id 的映射；标记文件不改写，降级后旧版本仍能识别。CLI 增加 `vm create --driver <id>`，其余 `vm` 子命令按归属自动路由。
- **VM 引用与根目录**：`driver.VMRef{DriverID, Name}` 的规范键为 `driverID:vmName`；`Router.ListAllVMs` 按完整引用去重，裸名称解析遇到跨驱动同名时返回歧义错误，调用方须显式指定驱动。每个 `guestDrivers` 条目用 `vmRoots` 声明相对 `<DataRoot>` 的斜杠路径，绝对路径、反斜杠与 `..` 均被拒绝；路由遍历所有已声明根（包括停用驱动）以保留「驱动不可用」条目。按 VM 的插件设置也以规范键持久化。
- **宿主共享服务**（驱动经反向调用复用）：体检报告、提交内存预检、大小核绑核、QMP 截屏与键入、缩略图、Guest Tools 注册、进程退出监视、任务进度、日志通道、托盘菜单。
- **VM 进程归宿主托管**：驱动不直接派生 QEMU，而是请求宿主代为启动并返回 PID。这样 VM 进程不随驱动进程的 Job Object 被回收（驱动崩溃或重启不误杀 VM），绑核、退出监视与冷重启补偿也只在宿主实现一份。
- **配置写入**：`reims-ctl set` 铁律约束 reims 管理的 VM；Linux 驱动自管配置文件，同样不允许 UI 拼接原始命令行。
- **Linux 驱动的自身难点**：WHPX 直接启动与 Win10 冷重启补偿复用；显示路径（QEMU 窗口或 virtio-gpu，3D 加速**待验证**）；cloud-init seed 生成；发行版镜像下载与校验；客体代理（qemu-guest-agent 或 Guest Tools Linux 版）。上游 `reims-ctl` 是否支持非 macOS 客体**待验证**；若将来支持，Linux 驱动可退化为其薄封装。
- 官方 Linux 驱动作为独立仓库的一方插件交付，用于验证驱动抽象；主程序不为它写特例代码。

### 5.4 Hook 与自动化

- **L1 规则 Hook**：条件 + 动作的声明式规则，条件只能引用宿主定义的事实（Windows 版本、GPU、驱动、能力位、运行时能力），动作只能产出 §4.4 的意图或受控动作，不图灵完备。覆盖「某宿主条件下追加参数」「启动后打开 SSH 终端」等大多数场景。
- **L3 代码 Hook**：Sidecar 订阅事件，经同一意图通道生效；`log.onLine` 以批量形式投递。
- **L2 脚本 Hook**：预留，启用条件见 §3.1。

#### 首批示例插件

| 示例 | 形态 | 默认 | 演示的机制 |
| :--- | :--- | :--- | :--- |
| **剪贴板互通** `builtin.bridge.clipboard` | 内置 Go 扩展 | 开启 | 服务依赖（依赖 Guest Tools 传输服务）、运行中启停与完整拆除、按 VM 设置立即生效、宿主与客体的功能协商、隐私（内容不入日志） |

**剪贴板互通**

- 拆分 Guest Tools：回环 HTTP 鉴权、客体代理、`REIMSTOOLS` 辅助盘与 VM 注册作为内置「Guest Tools 传输服务」，对外提供路由注册与客体功能协商；剪贴板、共享文件夹、盘符只读共享、防休眠与文本输入是其上的功能扩展，剪贴板第一个迁出。
- 激活时向传输服务注册剪贴板路由并启动宿主剪贴板监视，停用时二者随作用域释放；客体代理从配置接口得知功能关闭后停止轮询，旧版代理请求已关闭的路由时得到明确的「功能关闭」应答并退避。
- 设置：全局开关 + 按 VM 覆盖；方向（双向 / 仅宿主到客体 / 仅客体到宿主）；是否同步图片与大小上限；均立即生效。
- `vm.card` 显示连接状态；排障包只记录次数与错误，不记录剪贴板内容。

#### 其余内置扩展（由现有模块迁入）

| 内置扩展 | 对应现有模块 | 使用的扩展点 |
| :--- | :--- | :--- |
| `builtin.bridge.guest-tools` | `internal/guesttools`、`guesttools_flow.go` | 提供传输服务 + `vm.beforeStart`（注入桥接参数与环境变量）+ `vm.afterStart` + `vm.card`；共享文件夹、盘符共享、防休眠逐步拆为功能扩展 |
| `builtin.input` | `host/ime_hook_windows.go` | 提供输入服务与 `inputFilters`；IME 桥成为其上的功能，停用时卸载钩子线程 |
| `builtin.guest.macos` | `internal/macos/guest`、`internal/macos/installguide`、`macosdriver`、`vmstart.Prepare` 各步骤 | 静态 `guestDrivers` + `host.preflight` + 驱动内启动准备与冷重启意图 + 条件提供的 `ui.install-guide` 服务；设置 `install_guide`、`whpx_fallback`、`win10_cold_reboot` |
| `builtin.core`（系统插件） | `internal/plugin/builtin/core.go` | `themes`：默认主题 |

> 下一步：Guest Tools 的 macOS 客体代理与辅助盘镜像迁入 macOS 插件，传输服务留在宿主；启动准备改由驱动自己执行。见 [guest-plugin-migration.md](guest-plugin-migration.md) 步骤 2。

### 5.5 与上游补丁队列的边界

| 类别 | 归属 | 原则 |
| :--- | :--- | :--- |
| 引擎内部崩溃与 Hypervisor 层修复（WHPX 兼容、协程、构建锁文件等） | [运行时源码与补丁](https://github.com/yxc0915/reims-vgpu/blob/master/packaging/windows-runtime/patches/README.md)（编译期） | 外部插件无法等价替代，修复交由运行时仓库维护 |
| 窗口内部消息循环拦截（如 SDL 窗口内字符消息） | `patches/`，宿主侧做部分补偿 | 跨进程拦截需 DLL 注入，杀软误报风险高，不做成插件 |
| 宿主侧绕过、兜底补偿与宿客桥接 | 内置扩展（§5.4） | 运行时缺少对应补丁时平滑降级；依据运行时 `capabilities` 判断 |

### 5.6 插件自有界面

插件需要界面时按以下顺序选择形式，能用前一种就不用后一种：

| 形式 | 适用 | 渲染与信任 |
| :--- | :--- | :--- |
| **声明式界面** | 应用与按 VM 设置、VM 卡片信息、工具栏按钮与菜单、状态栏项、通知、确认框、表单对话框、任务进度 | 宿主原生渲染，自动跟随主题、语种、键盘操作与无障碍；只需低、中危权限 |
| **视图（`views`）与面板（`panels`）** | 自定义可视化、控制台、多步向导、需要自绘交互的页面 | 沙箱 iframe（不透明源），只经插件界面桥（bridge）与宿主通信，能力由权限约束 |
| **交互主题脚本** | 仅限主题的视觉与交互增强 | 主窗口受信任脚本（`ui:script`）；功能插件不得使用 |

**视图位置**（`views[].location`；面板仍按槽位嵌入，限高）：

| 位置 | 呈现 | 上限 |
| :--- | :--- | :--- |
| `sidebar` | 侧栏「扩展」分组中的导航项，点击后在主区域整页打开；导航项的图标、标题、角标与选中态由宿主绘制 | 每插件 2 个；超出部分折叠进「更多」 |
| `vm.tab` | VM 页内的标签页；以 `when` 限定驱动或能力位（如只对某驱动的 VM 显示控制台） | 每个 VM 页 4 个 |
| `settings` | 设置中的独立分节，用于放不进 Schema 表单的复杂设置 | 每插件 1 个 |
| `dialog` | 不常驻；由命令或 bridge 的 `ui.openView` 以模态打开，可返回结果 | 同一时刻 1 个 |

视图字段：`id`、`title`、`icon`（包内单色 SVG，宿主按令牌着色）、`location`、`entry`（包内 HTML）、`order`、`when`、`minWidth`。宿主负责外框：标题、返回、加载与错误占位、重试、尺寸、焦点进出与快捷键。视图惰性加载；同一时刻保持存活的视图有上限，切走的视图超过上限即卸载，插件停用时全部卸载。

**插件界面桥（`bridgeApi` 1.0）**：iframe 与宿主之间的请求/响应与事件消息，宿主只应答来源窗口为该 iframe 的消息，每个方法在 Go 侧按权限二次校验并限流。

| 命名空间 | 方法与事件 | 权限 |
| :--- | :--- | :--- |
| 握手 | `hello`：返回 `bridgeApi`、`features`、语种与书写方向、完整契约令牌、视图上下文（位置、所在 VM 的 `VMRef`） | 无 |
| `ui` | `notify`、`confirm`（宿主原生确认框）、`showForm`（以 Schema 弹出原生表单并返回值）、`setTitle`、`setBadge`、`openView`、`close`（`dialog` 返回结果）、`navigate`（只限宿主路由白名单）、`openExternal`（宿主确认后用系统浏览器打开） | `ui:notify` / `ui:slot` |
| `vm` | `list`、`get`（通用 VM 模型，不含敏感字段）；事件 `vm.stateChanged` | `vm:read` |
| `command` | `invoke`：只能调用本插件声明的命令；VM 启停等动作由命令处理方经 `vm:control` 执行 | `ui:slot` |
| `settings` | 读写本插件的应用级与按 VM 设置 | 无（限本插件） |
| `storage` | 本插件私有键值存储，位于 `data/<id>/`，有配额 | `fs:plugin_data` |
| `file` | `pick` / `save` 弹出宿主文件对话框，只返回不透明句柄；按句柄分块读写，不暴露路径 | `fs:pick` |
| `task` | 开始、更新、结束任务；在宿主任务区显示进度并可取消 | `task:progress` |
| `net` | `fetch` 经宿主代理发出（iframe 自身 `connect-src 'none'`） | `net:<origin>` |
| `events` | 订阅主题与语种变化、视图可见性、任务事件 | 无 |

大对象分块传输，单条消息设大小上限。宿主以 `/plugin-ui-kit/<uiApi>/` 提供界面套件（令牌样式表与常用控件样式），主题或语种变化时经 bridge 推送新令牌，插件界面因此与宿主外观一致，不必自带一套设计系统。

---

## 6. 插件包与清单

### 6.1 包格式与目录

- 插件包为 zip 归档，根目录含 `plugin.json`、`SHA256SUMS` 与可选签名（ed25519，签名覆盖 `SHA256SUMS`）。

| 路径（位于 `<DataRoot>/plugins/`） | 用途 |
| :--- | :--- |
| `state.json` | 启用状态、版本钉选、已批准权限快照、冲突偏好；写入用临时文件 + rename + `.bak`；**读取失败即报错，绝不视为空表** |
| `pkgs/<id>/<version>/` | 解压后的只读包体，多版本并存，回滚即切换 |
| `data/<id>/` | 插件私有可写目录，同时是 Sidecar 的工作目录 |
| `logs/<id>.log` | 插件 stderr 与宿主审计记录，限额轮转 |
| `index-cache.json` | 市场索引缓存（另有内嵌兜底副本） |

### 6.2 清单字段（`plugin.json`）

| 字段 | 说明 |
| :--- | :--- |
| `schema` | 清单格式版本 |
| `id` / `version` | 反向域名 id；SemVer |
| `name` / `description` | 多语种本地化文本（内置 `zh-CN` / `en-US` 及任意 BCP-47 扩展键），**无需执行插件代码即可读取** |
| `l10n` | 可选的包内私有词表目录（如 `"locales"`），存放 `<locale>.json` 供插件自身 UI、iframe 面板与 Sidecar 使用；独立语言包可通过 `pluginOverrides` 在外部补充或覆盖任意第三方插件的清单字段与私有词条 |
| `publisher` / `license` / `homepage` | 来源与许可，市场审核依据 |
| `engines` | `reims-go` 版本范围，以及所依赖契约面的范围：`pluginApi`、`uiApi`（主题与面板样式）、`bridgeApi`（视图与面板）；**下载前与激活前预检**（§6.3） |
| `platforms` | 如 `windows-x64` |
| `entry` | Sidecar 可执行文件、脚本文件、面板 HTML 根目录；层级由内容推导，不信任自报 |
| `contributes` | 各扩展点贡献（§4.2） |
| `requires` / `provides` | 服务与运行时依赖、提供的服务 |
| `permissions` | Host API 能力（§7.1） |
| `activation` | `onStartup` / `onVMEvent` / `onCommand` / `onPanel`，默认惰性激活 |
| `settings` | JSON Schema；扩展标注 `x-secret`（不回显、不进日志）、`x-effect`（立即生效 / 下次启动生效）与 `x-scope`（`app` 全局 / `vm` 按虚拟机，后者渲染在 VM 设置对应分组） |
| `defaultEnabled` | 安装或首次启动时的默认启用状态；仅内置扩展与随主程序附带的插件可为 `true` |
| `provenance` | **运行时包必填**：上游仓库与 commit、补丁清单与哈希、源码包文件名 |

### 6.3 契约版本与演进规则

公开契约分三个版本面，各自按 SemVer 演进，插件在 `engines` 中声明依赖范围：

| 版本面 | 范围 |
| :--- | :--- |
| `pluginApi` | 清单字段、扩展点、Hook 事件与载荷、权限名、Sidecar JSON-RPC 协议 |
| `uiApi` | 主题可依赖的界面契约：令牌、部件、状态属性、槽位目录、图层、布局选项、图标名、UI SDK |
| `bridgeApi` | 视图与面板的消息协议（§5.6） |

- **契约先于生态定全**：扩展点、槽位目录、视图位置与 bridge 方法在第三方插件依赖它们之前一次定全。目前生态只有语言包（只依赖 `pluginApi`），`uiApi` 与 `bridgeApi` 在首个第三方主题或界面插件出现前定稿为 `uiApi` 2.0 与 `bridgeApi` 1.0，定稿前可做不兼容清理。
- **公开即实现**：每个公开的扩展点、槽位、视图位置、图层与 bridge 方法在发布前都要有宿主实现和契约测试。前端构建检查每个槽位、视图位置与图层都被渲染；Go 测试检查每个扩展点都有消费者。尚未落地的项标为实验性：清单校验接受它，`plugin doctor` 警告，不受兼容承诺约束，市场不允许稳定版插件依赖它；某项在实现它的同一次变更中转为稳定。哪些项仍是实验性，以契约文件为准：`frontend/src/styles/ui-contract.ts`、`frontend/src/lib/bridgeContract.ts` 与 `internal/plugin/contract.go`（构建产物 `ui-contract.json`、`bridge-contract.json` 中的 `experimental` 部分），Go 测试保证三者一致，新增的 `contributes` 字段必须先在目录中登记状态。
- **主版本内只增不改**：新增字段一律可选，缺省时保持旧行为；新增枚举值（事件、视图位置、bridge 方法）只投递给声明了相应次版本的插件。改名、删除或改变语义只在主版本发生。
- **按特性协商，不按版本号猜**：宿主在 Sidecar 握手、bridge 握手与 UI SDK 中下发 `features` 列表（如 `view.sidebar`、`bridge.file.pick`、`layer.overlay`），插件据此降级。
- **未知字段**：宿主忽略清单中的未知字段并由 `plugin doctor` 警告，插件因此可以使用新字段同时兼容旧宿主；`engines` 下限高于宿主版本时拒绝安装与激活。
- **命名空间**：`builtin.*` 插件 id、`rg-` 前缀的类名、`data-rg-` 属性与契约令牌归宿主；主题自定义的 CSS 变量使用 `--theme-` 前缀（视图与面板在各自 iframe 内，不受此限）；命令 id 由宿主自动加上插件 id 前缀。
- **弃用**：先在至少一个次版本中给出 `plugin doctor` 警告与替代项，下一个主版本再删除；契约文件（`ui-contract.json`、bridge 类型定义）随版本发布，作者可在本地校验。

---

## 7. 权限、信任与安全边界

### 7.1 权限分级

| 等级 | 权限 | 审批 |
| :--- | :--- | :--- |
| **低** | `vm:read`（通用模型，不含敏感字段）、`ui:notify`、`task:progress`、`fs:plugin_data`、`log:read` | 启用时展示说明 |
| **中** | `vm:intent`、`runtime:source`、`net:<origin>`（经宿主代理发出）、`ui:slot`、`input:filter`（声明输入过滤规则）、`fs:pick`（经宿主文件对话框读写用户选中的文件） | 首次启用逐项确认 |
| **高** | `driver:vm`、`runtime:provider`、`process:spawn`、`vm:control`、`qmp:write`、`fs:vm_dir`、`fs:shared`、`host:clipboard`、`ui:script` | 强提示（展示可执行文件或脚本路径、SHA-256、发布者、许可证）并显式勾选；升级新增高危权限时暂停并要求重新批准 |
| **不存在** | 敏感字段读取、UAC 提权、重启 Windows、直写 `vm.toml` | 插件只能请求宿主发起人工确认流程 |

### 7.2 如实声明的信任边界

- L1、L2、L4 的权限由宿主强制。**L3 是原生代码，OS 层面无法约束**，权限只约束其对 Host API 的访问；安装与启用 L3 插件时明确告知「此插件能以你的账户身份执行任意操作」。
- 信任等级：`official`、`verified`、`community`、`dev`（本地链接，需开启开发者模式）。`official` / `verified` 有两个来源：一是包内 ed25519 签名与内置密钥匹配；二是包从项目自有市场索引安装，该索引在本次会话经 HTTPS 从内置地址拉取（非过期缓存），且包的 SHA-256 与索引条目一致，此时沿用索引标注的等级。经 `REIMS_GO_PLUGIN_MARKET_URL` 指向的第三方索引不能担保信任，其条目在市场中一律显示为 `community`。其余情况为 `community`（仅哈希）。
- 信任等级只用于标识来源，不豁免任何检查：所有安装包（含 `official`）都走同一套静态安全扫描、高危权限审批与 L3 可执行文件哈希确认；只有内置与随主程序附带的插件预先批准。
- 以 AppContainer 或低完整性级别运行 Sidecar 作为后续增强项评估。

### 7.3 UI 与本地接口安全

- 插件资源经 Wails AssetServer 的独立路由提供，路径带每次运行随机生成的令牌，校验目录穿越，附 `X-Content-Type-Options: nosniff` 与 CSP；SVG 一律禁脚本。
- iframe 视图与面板：`sandbox="allow-scripts"`（不加 `allow-same-origin`、`allow-popups`、`allow-top-navigation`）、`connect-src 'none'`；bridge 只应答来源窗口为自身 iframe 的消息，所有读写在 Go 侧按 `permissions` 二次校验并限流；文件只以句柄交换，网络只经宿主代理；主题令牌经 bridge 下发。
- 宿主本地 HTTP 接口（如 Guest Tools）拒绝 `Origin: null`、跨站请求与 `Sec-Fetch-Dest: iframe` 请求，防止被沙箱 iframe 或外部网页借道调用。

---

## 8. 进程监管与通信协议

- **协议**：stdin/stdout 双向 JSON-RPC 2.0，采用 `Content-Length` 分帧（LSP 风格）；握手交换 `pluginApi` 版本、能力、当前生效语种（`locale` / `fallbackChain`）及合并后的插件私有词表（`l10nBundle`），运行期切换界面语言时向已运行 Sidecar 广播 `plugin/localeChanged` 通知（不唤醒休眠进程）；stdout 只走协议帧，日志一律走 stderr 并由宿主采集。截图、磁盘镜像等大对象不进 JSON，经插件数据目录内的文件路径传递。
- **进程模型**：每个 L3 插件独立进程；全部放入设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 的 Job Object，宿主退出或崩溃时进程树一并回收；L2 脚本宿主额外设置进程内存与 CPU 时间上限。
- **健壮性**：单写协程 + 有界队列提供背压；所有请求可取消；回收依据进程句柄而非管道 EOF；子进程不继承协议管道，工作目录固定为 `data/<id>/`；崩溃后指数退避重启，连续失败熔断为 `failed`；升级与配置变更采用「先起新进程、旧进程处理完在途请求再退出」。
- **惰性与回收**：按 `activation` 惰性拉起；空闲超时回收；托盘常驻模式下只保留有活动 VM 或后台服务的 Sidecar。
- **GUI / CLI**：插件宿主位于核心包。需要常驻进程的能力（Sidecar、后台服务）由界面进程托管，与 Guest Tools 一致；CLI 经现有单实例交接走界面进程，`--data-root` 直连模式按需临时拉起所需 Sidecar，命令结束即回收。

### 8.1 资源预算（零外部插件零开销）

未安装任何外部插件时，插件系统不得明显增加占用。以引入插件系统前的版本为基线，在同一宿主上对比：

| 指标 | 预算 |
| :--- | :--- |
| 常驻内存（空闲、托盘常驻） | 增加 ≤ 3 MB |
| 冷启动到主窗口可交互 | 增加 ≤ 20 ms |
| 常驻进程、后台轮询与全局输入钩子 | 不新增 |
| `reims-go.exe` 体积 | 增加 ≤ 1.5 MB |
| 前端主包 | 插件管理页与 Schema 表单渲染器按需加载，不计入主包 |
| VM 启动前的 `reims-ctl set` 调用 | 不多于改造前（意图合并后至多一次） |

保障预算的实现纪律：

- 事件只在有订阅者时分发，无订阅者时不构造事件对象（尤其是 `log.onLine`）。
- 不引入状态轮询：Reconcile 只由安装、启停、设置变更触发；文件监视仅在开发者模式的本地链接上启用。
- 不预热：Sidecar、脚本宿主、iframe 面板与市场索引均在首次使用时创建或拉取。
- 只使用内置主题时不注入额外样式，UI SDK 仅在启用交互主题时加载。
- 体积较大的依赖（如嵌入式 JS 引擎）不默认编入主程序，引入前单独评估体积代价。

---

## 9. 分发、更新与恢复

- **安装来源**：本地包导入（首批）、市场索引（后续）、开发者模式本地目录链接。
- **随主程序附带的插件**：需要时可以标准插件包形式嵌入 `reims-go.exe`，信任等级为 `official`，版本跟随主程序；可启用/停用，不可卸载。
- **事务安装与静态准入门禁**：下载到 `tmp` → 校验 `SHA256SUMS` 与签名 → 核对包内 `id` / `version` 与预期一致（防偷换）→ 兼容预检 → 静态安全门禁（拦截 L1/L4 夹带可执行/系统脚本、L3 未声明二进制、SVG 主动脚本、`ui:script` 宿主逃逸或未声明联网、市场红线）→ 原子 rename 到 `pkgs/<id>/<version>` → 提交 `state.json`。任一步失败都不改变现状。对 L3 原生程序不声称“代码扫描安全”，仅核对清单完整性与 SHA-256 并向用户如实展示完整当前 Windows 账户权限说明。
- **市场索引与软撤回**：独立仓库发布轻量静态 `index.json`（二进制包托管在 GitHub Releases，复用运行时下载与代理逻辑；可通过 `REIMS_GO_PLUGIN_MARKET_URL` 配置镜像或 `off` 强制离线），含版本、`engines`、`platforms`、下载地址、SHA-256、签名者与软撤回列表（`withdrawn`，阻止新装并对存量用户展示替代建议）；首次打开市场或执行市场 CLI 命令时惰性拉取；唯一例外是首次启动设置页：系统语言不被内置 zh-CN / en-US 覆盖时，按系统语言查一次索引，若有匹配的语言包，就在设置页提供「同时安装」选项（默认勾选，选好数据目录后安装并启用）。索引条目可用 `locales` 显式声明语言包提供的语言，未声明时按标签与名称译文推断。使用内存 + `<DataRoot>/plugins/index-cache.json` 双层缓存与主程序内嵌兜底副本，网络失败不覆写有效缓存。
- **更新与回滚**：新旧版本并存、切换指针，保留最近若干版本；插件同样区分 `alpha` / `stable` 通道，默认只取 `stable`。
- **安全模式**：`reims-go --safe-mode` 跳过全部第三方插件，界面顶部显示横幅与插件管理入口；以启动哨兵文件检测上次插件初始化阶段异常退出，下次启动询问是否进入安全模式。
- **市场红线**：拒收含 Apple 专有文件、SMBIOS 真值或闭源固件的包；运行时包必须附源码与许可证。

---

## 10. GUI 与 CLI 接入

| 入口 | 内容 |
| :--- | :--- |
| CLI | `reims-go plugin list / search / install <zip\|id> / update [id] / pack <dir> / link <dir> / enable [--approve-high-risk] / disable / remove [--purge] / info / doctor [--json] [dir\|zip\|id] / locale <init\|check> / run <id> <command>`；`vm create --driver <id>` |
| 应用设置 → 插件 | 提供「已安装 / 插件市场」双视图（市场索引惰性加载）：系统插件（核心）不列出；其余显示来源与信任标签、权限摘要、安全扫描报告入口、启用开关、故障状态与日志入口；本地包导入前先展示三段式静态安全报告并执行硬门禁拦截 |
| 插件设置页 | 由 `settings` Schema 渲染，复用现有设置控件，标注生效时机 |
| VM 页面 | 按能力位显隐操作；`vm.toolbar` 菜单项支持 `when` 条件；`vm.card` 展示驱动或插件提供的键值信息 |
| 创建向导 | 先选驱动，再按驱动 `CreateSchema` 渲染专属表单 |

所有插件文案遵守 [`design-guidelines.md`](design-guidelines.md) §7，插件贡献的按钮与菜单不得占用页头主操作位。

---

## 11. 技术难点

1. **驱动抽象重构**：VM 详情模型与前端（VM 页、设置面板、托盘、CLI）深度耦合 macOS / reims 字段，需在不回归现有功能的前提下拆出通用模型与能力位，是工作量最大的一步。
2. **意图合并与参数归属**：多插件意图的冲突仲裁、账本与 `reims-ctl set` 的一致性、OpenCore 重建后重放（如客体语言）的时序。
3. **运行时契约脆弱**：`reims-ctl show` 目前为文本解析，第三方运行时若改变输出即破坏驱动；需以 `runtime_api` 严格版本化，并推动上游提供结构化输出。
4. **Windows 进程管理**：Job Object 与 VM 进程归属分离、孤儿进程、未签名 Sidecar 被杀软或 SmartScreen 拦截、非 ASCII 用户名路径。
5. **原生插件安全**：L3 无法沙箱化，只能依靠签名、审核、信任分级与透明告知。
6. **UI 一致性与自由度**：严格设计规范下以声明式贡献为主，iframe 面板需同步主题令牌、DPI、焦点与快捷键。
7. **UI 契约维护**：部件类名、状态属性与令牌成为公共 API 后，前端重构须连同 `uiApi` 版本与契约检查一起演进；交互主题脚本在主窗口内运行，只能靠信任分级与 SDK 约束，无法物理隔离。
8. **全局输入钩子**：低级鼠标钩子影响整个系统的输入延迟，回调必须极短且按需安装；SDL 捕获模式下的行为与杀软启发式误报需真机验证。
9. **公共 API 稳定性**：v0.x 核心演进快，首批扩展点必须克制并版本化，保持对上一 `pluginApi` 主版本的兼容窗口。
10. **Linux 客体图形与集成**：Windows 上缺少与 `reims-vgpu` 等价的 Linux 加速路径，cloud-init 与客体代理需要额外工程。
11. **合规**：第三方运行时的源码义务、插件许可证声明、插件排障内容的强制脱敏。
12. **资源占用**：惰性激活、空闲回收与面板释放，守住 §8.1 的资源预算与现有内存约束。

---

## 12. 分阶段演进与验收标准

从现有代码走到这里所述的客体驱动形态、并将 macOS 外置为插件的具体路径，见 [guest-plugin-migration.md](guest-plugin-migration.md)。

```mermaid
flowchart LR
    P0["Phase 0\n内部抽象\n(不对外)"] --> P1["Phase 1\n插件底座 + L1\n(主题/模板/运行时源/规则 Hook)"]
    P1 --> P2["Phase 2\n运行时种类"]
    P1 --> P3["Phase 3\nL3 Sidecar + Host API"]
    P3 --> P4["Phase 4\n官方 Linux 驱动"]
    P3 --> P5["Phase 5\n生态：签名/市场/iframe/L2"]
```

| 阶段 | 范围 | 验收标准 |
| :--- | :--- | :--- |
| **Phase 0** | 注册表与可逆作用域；驱动抽象（reims 为内置驱动）；启动准备与宿客桥接迁为内置扩展；Guest Tools 拆出传输服务与**剪贴板互通示例**；输入服务（IME 键盘钩子迁入）；参数归属账本；UI 契约 v1（令牌单一来源、部件类名、状态属性） | `go test ./...` 与前端构建通过；存量 VM 零迁移、行为零回归；剪贴板互通可在 VM 运行中开关且关闭后零残留（无残留路由与剪贴板监视）；可选内置扩展同样可独立停用且零残留，核心始终启用；满足 §8.1 资源预算 |
| **Phase 1** | 插件包与清单、事务安装、`state.json`、安全模式；插件管理页与 `reims-go plugin`；`inputFilters`；令牌主题与样式主题接口；图标、VM 模板、运行时源、规则 Hook | 以不发布的测试主题与示例声明式插件验证配色方案、字体、部件样式、状态装饰与启停零残留；损坏包与不兼容包在落盘前被拒绝；仍满足 §8.1 资源预算 |
| **Phase 2** | 运行时种类注册表、`runtime_api` 与 `capabilities`、来源展示 | 第二种运行时与官方运行时并存切换；不兼容组合被拦截并给出提示 |
| **Phase 3** | JSON-RPC 协议 v1、进程监管、反向 Host API、权限审批、代码 Hook、插件命令、排障采集、轻量 Go SDK | 死循环或崩溃的示例 Sidecar 不影响主窗口与运行中 VM；退出或禁用后无孤儿进程 |
| **Phase 4** | 独立仓库的官方 Linux 驱动 | 不修改主程序源码，经 GUI 与 CLI 完成 Linux VM 创建、WHPX 启动、绑核、截屏、SSH 与快照；真机验证 |
| **Phase 5** | 签名体系与市场索引、`uiApi` 2.0 与 `bridgeApi` 1.0 定稿（§5.1、§5.6、§6.3）、iframe 视图与面板、交互主题 UI SDK、按需引入 L2 脚本宿主 | 契约检查覆盖全部槽位、视图位置、图层与 bridge 方法，无「可声明但不渲染」项；第三方插件经审核上架；iframe 视图无法越权读取、联网或拿到文件路径；参照 dsh-claude-style 的功能清单逐项确认可由三档主题能力承载或列出缺口 |

---

## 13. 待决事项

1. **L2 脚本宿主是否需要**：仅当出现 L1 规则无法表达、又不适合要求作者交付原生 exe 的真实需求时引入；届时在纯 Go JS 引擎与 WASM 之间选型。
2. **市场形态与审核责任**：首批仅本地包导入；社区索引的维护者、审核流程与签名密钥托管方式待定。
3. **Sidecar 原生沙箱**：AppContainer / 低完整性级别的兼容性与维护成本待评估。
4. **上游结构化输出**：是否向上游提议 `reims-ctl show --json`，以及非 macOS 客体支持的计划，需核对上游实际进展（待验证）。
