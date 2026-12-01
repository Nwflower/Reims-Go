# PR 变更归属审查

> 以产生行为的实现为准。先定位改动发生在哪个组件，再决定提交仓库和验证范围。桌面或 CLI 是否有入口，只决定客户端是否也需要改动。

## 1. 确认归属

以 PR 实际目标分支与提交的差异为准。使用 GitHub 的「Files changed」或本地 `git diff <base>...<head>`，同时检查生成文件对应的源文件、补丁目标、依赖锁定和 CI 变更。先从用户入口沿调用链找到行为的实现，再按下表归属。

| 类别 | 行为或改动 | 实现归属 |
| :--- | :--- | :--- |
| 客户端 | GUI、CLI、虚拟机流程编排、宿主机体检及窗口集成、Guest Tools、运行时下载和安装 | `Reims-Go`。主要入口和模块见[系统架构](architecture.md)。 |
| 客户端运行时适配 | 构造命令和环境、调用已发布的 CLI / QMP 接口、解析结果以及处理版本、能力或错误 | `Reims-Go`。生效行为仍由被调用的组件实现。 |
| Reims vGPU 内核及控制工具 | `reims-ctl` 的配置、启动与参数语义，`reims-restore` 的恢复流程，Reims 的宿主图形、原生 VM 窗口及输入实现 | [`steelbrain/reims-vgpu`](https://github.com/steelbrain/reims-vgpu)。运行时所用改动以 [Reims vGPU fork](https://github.com/yxc0915/reims-vgpu) 的实际构建提交为准。 |
| QEMU 虚拟化层 | WHPX / TCG、客体机器与设备模型、`reims-graphics-pci` 的 PCI 设备侧、QMP 命令实现、`qcow2` 格式与迁移机制 | [`steelbrain/qemu-reims-vgpu`](https://github.com/steelbrain/qemu-reims-vgpu)。核对构建提交中的 `vendor/qemu` gitlink 及其来源。 |
| 独立上游工具 | `reims-util` 内的引导资源生成、安装镜像处理和工具自身的参数语义 | [`steelbrain/reims-util`](https://github.com/steelbrain/reims-util)。按运行时锁定的提交定位。 |
| 独立图形依赖 | Metal 到 Vulkan 的命令、资源和着色器转换实现 | [`steelbrain/metal2vulkan`](https://github.com/steelbrain/metal2vulkan)。按运行时锁定的提交定位。 |
| 其他独立引擎 | 引擎自身的执行、翻译和固件实现 | 对应引擎的源代码仓库。客户端的驱动注册、启动参数适配和状态展示仍归 `Reims-Go`。 |
| 运行时集成与分发 | 上游版本选取、依赖补丁、运行时编译、打包、能力清单及 Preview 发布 | [`yxc0915/reims-vgpu`](https://github.com/yxc0915/reims-vgpu) 的运行时流水线。构建及发布规则见[便携运行时与跨仓边界](architecture.md#便携运行时与跨仓边界)。 |

同一项功能可以涉及多个仓库。窗口安装引导调用已有运行时能力时，浮层、进度和流程编排属于客户端。若同时调整 Reims 原生窗口的事件语义，窗口实现属于 `reims-vgpu`，调用和交互留在客户端。挂起功能同理，GUI / CLI 和任务状态属于客户端，QEMU 的迁移或设备状态实现属于 QEMU；运行时再负责选取具备该能力的版本。

## 2. 审查客户端独立性

- 客户端 CI 仅从 `Reims-Go` 源码检出完成前端构建、Go 检查和应用产物构建；运行时源码、编译工具链和运行时发布产物由运行时仓库管理，客户端自行发布应用并在虚拟机运行前下载、校验或导入兼容的独立运行时。
- 客户端通过约定的子进程接口和协议调用运行时，配置写入沿用 [`reims-ctl set`](design-guidelines.md#设计定位与配置原语)；需要新增命令、参数、字段或能力时在负责组件实现，并在客户端附上对应接口证据。
- 客户端 PR 须写明验证使用的运行时与最低要求；依赖新能力时优先读取运行时声明的能力或版本，在旧版、缺失运行时和不支持该能力的场景下明确禁用、提示或保留既有流程，用户默认仍走受支持的 `stable` 通道。
- 跨仓改动须按归属拆分 PR，客户端 PR 链接底层 PR、提交或运行时版本并列出合并顺序与兼容路径；临时依赖补丁由运行时仓库记录目标仓库、适用提交和退役条件。

## 3. PR 描述与合并检查

提交者在 PR 描述中附上以下信息。纯文档或纯客户端改动可将无关字段写为「不适用」。

```markdown
## 变更归属

- 用户可见行为
- 变更位置与责任仓库
- 上游证据（仓库、commit、文件及行号）
- 跨仓依赖（关联 PR、合并顺序、运行时要求）
- 旧版或缺失运行时的表现

## 验证

- 已通过的检查及运行时版本
- 待验证场景及其影响
```

审查者在合并前核对以下各项。

- [ ] 差异中的客户端、内核、独立依赖和分发变更均已注明归属。跨仓实现已拆分并可追溯。
- [ ] 客户端能独立通过其 CI。行为变更已按影响验证 GUI、CLI 或两者的正常入口。
- [ ] 底层或打包改动有负责仓库的验证证据。涉及运行时发布时，核对 `manifest.json` 中的来源提交、补丁与能力声明，以及相应的 [`alpha` 准入与 `stable` 冒烟要求](architecture.md#便携运行时与跨仓边界)。
- [ ] 上游行为已定位到对应提交和源码行号。真机或兼容性覆盖不足的场景标明「待验证」，合并前明确其对客户端发布和能力开放的影响。

## 4. 自动审核

[PR Review](../.github/workflows/pr-review.yml) 在 PR 新建、重新打开或推送新提交时运行，覆盖来自 Fork 的 PR。`github-actions[bot]` 提交 `Comment` 类型的 Review，能定位到改动行的问题会随附行内评论。审核建议供维护者参考，合并仍按本仓库的人工审查流程执行。

自动审核先读取默认分支最新提交并对照同路径的主线改动，判断合并价值和功能完整性，再检查旧版数据及配置升级、UI 一致性、重复逻辑和可精简分支。审核附上当前 PR 提交的 CI 记录、待实测的关键用例和合并建议。回复优先跟随作者在 PR 正文中实际使用的语言，其次参考标题，无法判断时使用英文。工作流最多等待 CI 约四分钟，CI 的现有 Go、前端、桌面构建及 WebView2 冒烟步骤提供实测证据，宿主机、升级和运行时场景以各自实际覆盖为准。

在目标仓库的 **Settings → Secrets and variables → Actions** 配置以下项目。

| 类型 | 名称 | 值 |
| :--- | :--- | :--- |
| Secret | `PR_REVIEW_LLM_KEY` | 模型 API Key。使用默认端点时填写 GLM Coding Plan 的 Key。 |
| Variable（可选） | `PR_REVIEW_LLM_BASE_URL` | Anthropic Messages 兼容 Base URL，默认 `https://open.bigmodel.cn/api/anthropic`，请求路径为 `/api/anthropic/v1/messages`。 |
| Variable（可选） | `PR_REVIEW_LLM_MODEL` | 模型 ID，默认 `glm-5.4`。 |

如果公开仓库的 Actions 事件策略阻止 `pull_request_target`，由仓库管理员在 **Settings → Actions → Policies** 为 `.github/workflows/pr-review.yml` 配置允许该事件的策略。工作流从默认分支加载审核脚本，将 GitHub API 返回的差异作为文本交给 [OpenCode](https://docs.bigmodel.cn/cn/coding-plan/tool/opencode)，模型工具全部禁用。GitHub 写入权限仅用于提交审核意见。[GitHub 事件策略文档](https://docs.github.com/en/actions/how-tos/administer/control-workflow-execution)

工作流合入默认分支并配置密钥后，可在 **Actions → PR Review → Run workflow** 输入一个开放 PR 的编号。单次读取最多 300 个变更文件，PR 文本差异总量约 40 万字符，单文件约 3.6 万字符。审核会显示范围，使用 512,000 tokens 的模型上下文预算和 32,768 tokens 的输出上限。请求采用低档推理强度，给审核正文保留输出预算。公开审核摘要包含四项短结论和最多三条待实测项，随附最多五条行内意见。PR 版本、对照主线和 CI 结果相同时会跳过重复审核。缺少密钥时跳过，模型请求或发布失败时在 Actions 中显示失败。
