# AGENTS.md

面向在本仓库工作的 AI Agent 与协作者。

## 仓库定位

Reims-Go 是面向 Windows x86-64 的免编译 macOS 虚拟机桌面启动器与工作台，桌面窗口与命令行共用同一份 Go 核心。

上游 [`steelbrain/reims-vgpu`](https://github.com/steelbrain/reims-vgpu) 提供虚拟显卡引擎、Metal 转 Vulkan 运行库与底层命令行工具。本仓库负责客户端界面、命令行外壳、硬件体检、宿客协作、恢复点与插件托管。便携运行时的编译、依赖补丁、打包与预览发布由 [Reims vGPU fork 的构建流水线](https://github.com/yxc0915/reims-vgpu/blob/master/.github/workflows/runtime-preview.yml) 独立负责。

## 存储与调试目录纪律

1. 便携运行时、系统镜像、虚拟磁盘与快照只保存在用户本地指定的数据目录，不提交到仓库，也不放入 `.debug/`。
2. 开发与排查产生的临时脚本、截图、日志、构建缓存与隔离运行产物一律写入仓库根目录的 `.debug/`，不读写系统临时目录。
3. `.debug/` 顶层只允许 [`scripts/debug/paths.mjs`](scripts/debug/paths.mjs) 声明的五个子目录（`tmp`、`work`、`cache`、`runs`、`worktrees`），`node scripts/debug/check.mjs` 会拒绝顶层出现其他条目。
4. 禁止在命令行内联多行脚本；确需多行脚本时先写入 `.debug/tmp/` 或所属工单的 `tmp/` 再执行。新逻辑、文案与规则直接用编辑工具修改，机械批量改动跑完脚本后须通读完整 `git diff` 并通过校验。
5. 当前会话可完成的小修改、只读检查与一次性试验直接进行，不建工单；仅在需要跨会话恢复、多方交接或持续积累验收证据时使用工单。任务完成后及时清理临时草稿，值得长期保留的探针沉淀为正式单元测试或 `scripts/` 工具脚本。
6. 根目录文档与 `docs/` 严禁引用具体工单编号或 `.debug/tmp/` 会话实例路径。

| 命令 | 用途 |
| :--- | :--- |
| `node scripts/debug/tmp.mjs new <label>` | 创建带属主记录的临时会话目录并打印路径 |
| `node scripts/debug/tmp.mjs run <label> -- <cmd>` | 注入 `REIMS_TMP_DIR` 执行命令，成功自动清理，失败保留现场 |
| `node scripts/debug/tmp.mjs list \| close <id> \| gc [--yes]` | 查看、关闭或回收已退出且超期的临时会话目录 |
| `node scripts/debug/work.mjs new <slug> --title "…"` | 创建跨会话工单目录与材料子目录 |
| `node scripts/debug/work.mjs start \| verify \| review \| close <id>` | 推进工单状态，`close` 校验通过后删除工单目录 |
| `node scripts/debug/worktree.mjs add\|remove <path> [ref]` | 安全创建或移除临时工作树（移除前自动解除目录联接） |
| `node scripts/debug/check.mjs` | 校验 `.debug/` 目录白名单、会话记录、工单与持久文档卫生 |

## 事实核验与安全规则

1. 引用上游工具行为时以一手源码提交和位置为准，未经真机实测的结论必须显式标明「待验证」。
2. 提权开启系统虚拟化、重启 Windows、执行客体图形安装向导、向上游提交 PR、将运行时晋升为 `stable` 正式版，均须由人确认触发。
3. 严禁向仓库提交 SMC OSK、真实硬件序列号、MAC 地址、任何 Apple 系统镜像、解密固件或闭源二进制。
4. 运行时清单 `manifest.json` 必须如实记录上游源码提交与实际应用的全部补丁，带补丁的构建不得宣称为纯上游产物。
5. 客户端默认只向用户提供通过真机冒烟并经人工确认的 `stable` 通道运行时。
6. 凡属上游管理的虚拟机配置一律通过 `reims-ctl set` 写入，不直接改写 `vm.toml`。
7. 捕获异常后必须执行上报错误、记录诊断告警或回退状态等明确处理，前端测试会自动拦截空异常捕获块。
8. `docs/` 只存放当前生效且删掉会影响编码的文档，采用主谓清晰的简单句说明现状，不写本机路径、排期历史、内部变量函数名或「粗体标题加冒号」的口号句式。

## 版本变更与开源合规

面向用户或集成方的变化随改动写入 `changes/<slug>.json`，准备正式版时编入 [`CHANGELOG.md`](CHANGELOG.md)，格式与命令见 [`docs/changelog.md`](docs/changelog.md)。

Reims-Go 自身代码采用 [Apache-2.0](LICENSE) 协议。便携运行时以独立子进程和独立压缩包形式集成，公开运行时发布必须同处附带对应源码包、本地补丁与完整许可证文本（见 [`NOTICE.md`](NOTICE.md)）。应用不打包也不托管任何 Apple 系统文件。

## 文档导航

| 文档 | 说明 |
| :--- | :--- |
| [English](README.md) / [简体中文](README.zh-CN.md) | 项目总览、核心特性与快速开始，默认英文 |
| [`CHANGELOG.md`](CHANGELOG.md) | 客户端版本更新日志 |
| [`docs/architecture.md`](docs/architecture.md) | 系统边界、进程通信、安全隔离与便携运行时契约 |
| [`docs/design-guidelines.md`](docs/design-guidelines.md) | 状态模型、界面层级与文案规范 |
| [`docs/plugin-architecture.md`](docs/plugin-architecture.md) | 插件隔离模型、包清单与公开契约规则 |
| [`docs/testing.md`](docs/testing.md) | 分级测试命令与并发隔离规则 |
| [`docs/pr-review-guidelines.md`](docs/pr-review-guidelines.md) | PR 跨仓归属审查与自动审核规范 |
| [`docs/changelog.md`](docs/changelog.md) | 双语变更片段格式与版本编入流程 |
| [运行时补丁与上游跟踪](https://github.com/yxc0915/reims-vgpu/blob/master/packaging/windows-runtime/patches/README.md) | 外部运行时仓库源码入口与依赖补丁 |
