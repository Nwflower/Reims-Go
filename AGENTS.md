# AGENTS.md（Reims-Go）

> 面向在本仓库工作的 AI Agent 与协作者。

## 仓库定位

**`reims-go`** 是面向 Windows x86-64 的免编译 `reims-vgpu` macOS 虚拟机桌面启动器与工作台（Go + Wails，GUI 与 CLI 共用核心）。

与上游 [`steelbrain/reims-vgpu`](https://github.com/steelbrain/reims-vgpu) 的分工：
- **`reims-vgpu`**：底层引擎（QEMU 分支、`reims-graphics-pci`、`metal2vulkan`、`reims-ctl`、`reims-util`）。
- **`reims-go`（本仓库）**：桌面应用、命令行包装与运行时下载管理，提供开箱即用的环境体检、离线装机、硬件调优、Guest Tools、恢复点与 CoW 派生能力。

## 存储与产物边界

1. **大体积文件严禁入库**：便携运行时包、macOS 安装包、`.qcow2` 磁盘与快照一律保存在用户或开发者本地指定的 `<DataRoot>`（推荐非系统盘），不得提交到仓库，也不放入 `.debug/`。
2. **禁止使用系统临时目录存放任务中间产物**：开发与排查产生的临时脚本、截图、日志、构建/测试缓存与隔离运行产物一律写入仓库根目录的 `.debug/`（已加入 `.gitignore`，严禁提交），不读写系统临时目录（`%TEMP%` / `/tmp`）。
3. **临时文件及时退役**：任务完成后清理草稿与会话目录；值得长期保留的探针沉淀为正式单元测试（`*_test.go`）或 `scripts/` 下的工具脚本，不留在 `.debug/`。

## 调试目录与临时产物纪律（`.debug/`）

1. **顶层目录白名单**：`.debug/` 顶层只允许 [`scripts/debug/paths.mjs`](scripts/debug/paths.mjs) 声明的 5 个子目录，任何工具与脚本必须写入其中之一，`node scripts/debug/check.mjs` 会拒绝顶层出现其他杂项：
   - `.debug/tmp/` — 一次性会话临时产物，由 `scripts/debug/tmp.mjs` 创建、记录属主 PID 并回收。
   - `.debug/work/` — 跨会话工单与交接材料（含 `refs/`、`shots/`、`tmp/` 与 `work.md`），由 `scripts/debug/work.mjs` 管理。
   - `.debug/cache/` — 可由源码树重建的本地工具缓存。
   - `.debug/runs/` — 本地运行输出（日志、抓包、报告、追踪与隔离运行目录）。
   - `.debug/worktrees/` — 临时 Git 工作树，由 `scripts/debug/worktree.mjs` 管理（移除前先解除 Windows Junction / 符号链接，避免误删主树 `frontend/node_modules`）。
2. **脚本与命令行红线**：
   - **禁止在命令行内联长多行脚本**：需要多行脚本时，先写入 `.debug/tmp/`（或所属工单的 `tmp/`）再执行。
   - **作者修改走编辑工具**：新逻辑、文案与规则变更直接通过编辑工具修改；跨文件机械改造（重命名、批量改路径、语法迁移）可将脚本放在 `.debug/tmp/` 运行，执行后通读完整 `git diff` 并通过全部校验，脚本不得编写新逻辑。
3. **一次性临时目录与工单分工**：
   - 范围明确、当前会话可完成的小修改、只读检查和一次性试验直接进行，不建工单；无中间产物时不创建临时目录。
   - 用户显式要求工单，或任务需要跨会话恢复、多人/多 Agent 交接、持续积累验收证据时，再通过 `work.mjs` 建立或复用工单。
   - 一次性产物用 `node scripts/debug/tmp.mjs new <label>` 或 `run <label> -- <command>`（向子进程注入 `REIMS_TMP_DIR`）：正常结束（退出码 0）自动删除目录，失败保留证据供排查；超期（24 小时）且属主进程已退出的残留由 `gc --yes` 回收，存活进程与符号链接/Junction 受保护。
   - 工单按 `draft → active → review → close` 流转；`close` 校验通过后删除整个工单目录。
   - **持久文档零引用**：`README.md`、`README.en.md`、`CHANGELOG.md`、`AGENTS.md` 与 `docs/` 严禁引用具体工单 ID 或 `.debug/tmp/` 会话实例路径。

| 命令 | 用途 |
| :--- | :--- |
| `node scripts/debug/tmp.mjs new <label>` | 在 `.debug/tmp/` 创建带属主记录的会话目录并打印路径 |
| `node scripts/debug/tmp.mjs run <label> -- <cmd>` | 注入 `REIMS_TMP_DIR` 执行命令；成功自动删除，失败保留证据 |
| `node scripts/debug/tmp.mjs list \| close <id> \| gc [--yes]` | 查看、关闭或回收已退出且超期的临时会话目录 |
| `node scripts/debug/work.mjs new <slug> --title "…"` | 在 `.debug/work/` 创建工单及 `refs/`、`shots/`、`tmp/` |
| `node scripts/debug/work.mjs start \| verify \| review \| close <id>` | 推进工单状态；`close` 校验后删除工单目录 |
| `node scripts/debug/work.mjs path <id> [tmp\|refs\|shots]` | 打印工单材料目录绝对路径；`paths <id>` 打印工单声明的文件列表 |
| `node scripts/debug/worktree.mjs add\|remove <path> [ref]` | 在 `.debug/worktrees/` 安全创建或移除临时工作树 |
| `node scripts/debug/check.mjs` | 校验 `.debug/` 顶层白名单、临时会话、工单与持久文档引用 |

## 事实核验与安全规则

1. **上游行为以一手源码为准**：引用 `reims-ctl` / `reims-vgpu` 行为时核对对应上游 commit 与 `文件:行号`；未实测项显式标注「待验证」。
2. **人工确认红线**：UAC 提权启用 WHPX、重启 Windows、macOS 图形安装向导、向上游提交 PR、将运行时升级为 `stable` 正式发布，均须由人确认触发。自动化例外：Reims vGPU fork 的 Preview 工作流每天构建，通过 `alpha` 准入检查后在运行时仓库发布 GitHub 预发布。
3. **敏感与专有内容零入库**：严禁提交 SMC OSK、SMBIOS 真实序列号、MAC 地址、任何 Apple IPSW / BaseSystem / 解密固件或闭源二进制。
4. **构建职责**：本仓库构建并发布客户端。便携运行时的编译、打包、依赖补丁和 Preview 发布由 [Reims vGPU fork 的 CI](https://github.com/yxc0915/reims-vgpu/blob/master/.github/workflows/runtime-preview.yml) 负责。
5. **运行时包如实声明来源**：`manifest.json` 必须写清上游各仓库 commit 与实际应用的全部补丁；带补丁的包不得宣称为纯上游构建。
6. **默认用户只拿 `stable` 通道**：CI 产物先入 `alpha`，经真实宿主冒烟并人工确认后才升为 `stable`（见 [`docs/portable-runtime-spec.md`](docs/portable-runtime-spec.md)）。
7. **配置写入只走 `reims-ctl set`**：不直接改写 `vm.toml`，保证上游校验与 OpenCore 重建生效（见 [`docs/design-guidelines.md`](docs/design-guidelines.md)）。
8. **文档维护纪律**：`docs/` 只存放当前生效的长期文档，使用单一事实来源；不写私人本机路径、日期补丁式叙事、易过时的伪代码/ASCII 草图；一次性排查、审视与排期记录留在 Issue 或 PR 中。
9. **禁止空 `catch` 吞错**：严禁编写带有空代码块（含仅注释或空语句）的 `catch` 语句或空回调（如 `catch {}`、`catch (e) {}`、`.catch(() => {})`、`.then(..., () => {})`）把失败静默包装成成功；捕获异常后必须执行明确的错误处理（上报/展示错误、记录诊断告警、分类过滤预期错误并重抛其余异常，或显式回退状态）。该约束由 [`frontend/scripts/test-no-empty-catch.mjs`](frontend/scripts/test-no-empty-catch.mjs) 在 `pnpm --dir frontend test` 中强制校验。

## 开源合规边界

- `reims-go` 自身代码（Go 后端与前端外壳）采用 [Apache-2.0](LICENSE) 协议。
- 运行时组件（QEMU、`reims-ctl` / `reims-vgpu` / `metal2vulkan` 及 MSYS2 CLANG64 / libva 动态库）以独立子进程和独立压缩包形式集成。公开仓库通过 GitHub Release 分发运行时时，每个运行时 Release **必须**同处附带对应源码包（含本地补丁与 MSYS2 copyleft 源码）及完整许可证文本（[`NOTICE.md`](NOTICE.md) / `licenses/`），详见 [`docs/portable-runtime-spec.md`](docs/portable-runtime-spec.md)。
- 不打包、不托管任何 Apple 系统文件；macOS 安装包与恢复镜像均由用户端直连 Apple 服务器获取或本地导入。

## 文档导航

- [`README.md`](README.md) / [`README.en.md`](README.en.md) — 项目总览、核心特性与快速开始（中英双语）
- [`CHANGELOG.md`](CHANGELOG.md) — 应用版本更新日志
- [`docs/roadmap.md`](docs/roadmap.md) — 公开路线图与近期重点
- [`docs/architecture.md`](docs/architecture.md) — 系统架构、模块职责与安全边界
- [`docs/design-guidelines.md`](docs/design-guidelines.md) — 产品与界面设计规范（配置原语、状态模型、视觉与文案）
- [`docs/pr-review-guidelines.md`](docs/pr-review-guidelines.md) — PR 变更归属、跨仓交付与客户端独立性审查
- [`docs/portable-runtime-spec.md`](docs/portable-runtime-spec.md) — 便携运行时打包、发布通道与合规规范
- [`docs/plugin-architecture.md`](docs/plugin-architecture.md) — 插件系统架构与扩展接口规范
- [`docs/guest-plugin-migration.md`](docs/guest-plugin-migration.md) — 客体插件化与 macOS 剥离的迁移路径
- [运行时补丁与上游跟踪](https://github.com/yxc0915/reims-vgpu/blob/master/packaging/windows-runtime/patches/README.md) — 运行时源码入口与依赖补丁
