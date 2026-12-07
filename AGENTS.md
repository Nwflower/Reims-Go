# AGENTS.md

面向在本仓库工作的 AI Agent 与协作者。

## 仓库定位

Reims-Go 是面向 Windows x86-64 的免编译 macOS 虚拟机桌面启动器与工作台，桌面窗口与命令行共用同一份 Go 核心。

`steelbrain/reims-vgpu` 是虚拟显卡引擎、Metal 转 Vulkan 运行库与底层命令行工具的技术上游。本仓库负责客户端界面、命令行外壳、硬件体检、宿客协作、恢复点与插件托管。 [技术上游](https://github.com/steelbrain/reims-vgpu)

Reims-Go 发布的便携运行时基于团队独立维护的 `reims-go/reims-vgpu` 和 `reims-go/qemu-reims-vgpu` 构建。运行时维护仓库通过 `vendor/qemu` 固定团队 QEMU 仓库的提交，并负责编译、依赖补丁、打包和预览发布。 [运行时维护仓库](https://github.com/reims-go/reims-vgpu) · [QEMU 维护仓库](https://github.com/reims-go/qemu-reims-vgpu) · [运行时构建流程](https://github.com/reims-go/reims-vgpu/blob/master/.github/workflows/runtime-preview.yml)

Apple 芯片 Mac 的实验性后端使用独立 `nivfold` 仓库中的原生运行器。虚拟设备、安装事务和运行器测试归 Nivfold；此仓库只维护客户端及兼容协议适配。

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
8. `docs/` 只存放当前生效且删掉会影响编码的文档，采用主谓清晰的简单句说明现状，不写本机路径、排期历史或「粗体标题加冒号」的口号句式；文档与注释均避免出现包名、类名、函数名、内部变量名与伪代码，防止文档随重构腐化。
9. 手写 Go、前端与脚本源文件以 750 行为停机线（D1）；接近上限时按职责拆分而非继续追加，存量超标文件不得超过基线天花板。方向性决策按 D1 门槛写入 `docs/adr/`，并在代码注释按 `D<n>` 引用。

## PR 模型与编程工具申报

提交新 PR 时，在描述正文逐行如实申报参与代码编写的模型和编程工具。行格式与示例只写在 [PR 模板](.github/PULL_REQUEST_TEMPLATE.md)，由 [`scripts/ci/pr-model.mjs`](scripts/ci/pr-model.mjs) 校验。

缺少模型或编程工具申报的 PR 直接关闭。纯人工编写的提交不予合并。此规则仅适用于生效后新建的 PR，已创建的 PR 继续按原规则处理。

## 版本变更与开源合规

面向用户或集成方的变化随改动写入 `.github/changes/<slug>.json`，准备正式版时编入 [`CHANGELOG.md`](CHANGELOG.md)，格式与命令见 [`docs/changelog.md`](docs/changelog.md)。

Reims-Go 自身代码采用 [Apache-2.0](LICENSE) 协议。便携运行时以独立子进程和独立压缩包形式集成，公开运行时发布必须同处附带对应源码包、本地补丁与完整许可证文本（见 [`NOTICE.md`](NOTICE.md)）。应用不打包也不托管任何 Apple 系统文件。

## 文档导航

开始处理用户任务前，先按下表定位修改目标涉及的领域，并阅读对应的规范。跨领域任务须查阅各相关规范。任务范围变化时，先补读新领域的规范。

### 仓库规范

| 涉及领域 | 文档名称 | 位置 |
| :--- | :--- | :--- |
| 核心分层、跨仓归属、运行时契约和数据迁移 | 系统架构 | [docs/architecture.md](docs/architecture.md) |
| 领域规范术语与禁用近义词 | 领域术语表 | [GLOSSARY.md](GLOSSARY.md) |
| 方向性架构决策与编号索引 | 架构决策 | [docs/adr/README.md](docs/adr/README.md) |
| 运行时下载、安装、版本门槛和分发 | 运行时客户端版本兼容规范 | [docs/runtime-client-compatibility.md](docs/runtime-client-compatibility.md) |
| 界面、状态模型、生产文案和操作反馈 | 产品与界面设计规范 | [docs/design-guidelines.md](docs/design-guidelines.md) |
| 插件、驱动扩展接口、权限和分发 | 插件系统架构 | [docs/plugin-architecture.md](docs/plugin-architecture.md) |
| 测试选择、构建检查、冒烟和并发隔离 | 测试 | [docs/testing.md](docs/testing.md) |
| 网络模式、Npcap 桥接、出口热切和驱动安装 | 网络管理 | [docs/networking.md](docs/networking.md) |
| 提交、PR 描述、跨仓审查、合并检查、Issue 分诊和定期代码诊断 | PR 变更归属审查与 GitHub 自动化 | [docs/pr-review-guidelines.md](docs/pr-review-guidelines.md) |
| PR 验证记录和合并前核对 | PR 模板 | [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md) |
| 用户可见变更、更新日志与发布说明 | 更新日志编写与发布 | [docs/changelog.md](docs/changelog.md) |
| 开源许可、依赖声明和运行时分发合规 | Apache License 2.0、Third-Party Notices | [LICENSE](LICENSE) · [NOTICE.md](NOTICE.md) |

### 专题与关联仓库

| 涉及领域 | 文档名称 | 位置 |
| :--- | :--- | :--- |
| 挂起恢复所用运行时的编号和兼容判定 | Alpha 运行时编号与挂起兼容性规范 | [reims-go/reims-vgpu 的 packaging/windows-runtime/versioning.md](https://github.com/reims-go/reims-vgpu/blob/master/packaging/windows-runtime/versioning.md) |
| 运行时源码、依赖补丁和补丁退役 | 运行时源码与依赖补丁 | [reims-go/reims-vgpu 的 packaging/windows-runtime/patches/README.md](https://github.com/reims-go/reims-vgpu/blob/master/packaging/windows-runtime/patches/README.md) |
| FileVault 开机输入与启动镜像 | FileVault 开机输入镜像构建 | [scripts/filevault-input/README.md](scripts/filevault-input/README.md) |
| 虚拟机系统盘性能测量 | 系统盘小文件 I/O 基准与采样工具 | [scripts/io-bench/README.md](scripts/io-bench/README.md) |
| 跨会话工单与 Agent 交接 | 调试工单模板 | [scripts/debug/work-template.md](scripts/debug/work-template.md) |

项目总览见 [English](README.md) 和 [简体中文](README.zh-CN.md)。已发布的客户端变更见 [CHANGELOG.md](CHANGELOG.md)。新增、移动或废止规范时同步更新本节。
