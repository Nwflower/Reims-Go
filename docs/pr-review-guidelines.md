# PR 变更归属审查与 GitHub 自动化

> 以产生行为的实现为准。先定位改动发生在哪个组件，再决定提交仓库和验证范围。桌面或 CLI 是否有入口，只决定客户端是否也需要改动。

## 1. 确认归属

以 PR 实际目标分支与提交的差异为准。使用 GitHub 的「Files changed」或本地 `git diff <base>...<head>`，同时检查生成文件对应的源文件、补丁目标、依赖锁定和 CI 变更。先从用户入口沿调用链找到行为的实现，再按下表归属。

| 类别 | 行为或改动 | 实现归属 |
| :--- | :--- | :--- |
| 客户端 | GUI、CLI、虚拟机流程编排、宿主机体检及窗口集成、Guest Tools、运行时下载和安装 | `Reims-Go`。主要入口和模块见[系统架构](architecture.md)。 |
| 客户端运行时适配 | 构造命令和环境、调用已发布的 CLI / QMP 接口、解析结果以及处理版本、能力或错误 | `Reims-Go`。生效行为仍由被调用的组件实现。 |
| Reims vGPU 内核及控制工具 | `reims-ctl` 的配置、启动与参数语义，`reims-restore` 的恢复流程，Reims 的宿主图形、原生 VM 窗口及输入实现 | [`steelbrain/reims-vgpu`](https://github.com/steelbrain/reims-vgpu)。运行时所用改动以 [Reims vGPU fork](https://github.com/reims-go/reims-vgpu) 的实际构建提交为准。 |
| QEMU 虚拟化层 | WHPX / TCG、客体机器与设备模型、`reims-graphics-pci` 的 PCI 设备侧、QMP 命令实现、`qcow2` 格式与迁移机制 | [`steelbrain/qemu-reims-vgpu`](https://github.com/steelbrain/qemu-reims-vgpu)。核对构建提交中的 `vendor/qemu` gitlink 及其来源。 |
| 独立上游工具 | `reims-util` 内的引导资源生成、安装镜像处理和工具自身的参数语义 | [`steelbrain/reims-util`](https://github.com/steelbrain/reims-util)。按运行时锁定的提交定位。 |
| 独立图形依赖 | Metal 到 Vulkan 的命令、资源和着色器转换实现 | [`steelbrain/metal2vulkan`](https://github.com/steelbrain/metal2vulkan)。按运行时锁定的提交定位。 |
| Apple 芯片 Mac 原生运行器 | 虚拟机设备、安装事务、实例锁、查看器和关机协议 | 独立 `nivfold` 仓库。客户端的驱动注册、命令适配与任务界面仍归 `Reims-Go`。 |
| 其他独立引擎 | 引擎自身的执行、翻译和固件实现 | 对应引擎的源代码仓库。客户端的驱动注册、启动参数适配和状态展示仍归 `Reims-Go`。 |
| 运行时集成与分发 | 上游版本选取、依赖补丁、运行时编译、打包、能力清单及 Preview 发布 | [`reims-go/reims-vgpu`](https://github.com/reims-go/reims-vgpu) 的运行时流水线。构建及发布规则见[便携运行时与跨仓边界](architecture.md#便携运行时与跨仓边界)。 |

同一项功能可以涉及多个仓库。窗口安装引导调用已有运行时能力时，浮层、进度和流程编排属于客户端。若同时调整 Reims 原生窗口的事件语义，窗口实现属于 `reims-vgpu`，调用和交互留在客户端。挂起功能同理，GUI / CLI 和任务状态属于客户端，QEMU 的迁移或设备状态实现属于 QEMU；运行时再负责选取具备该能力的版本。

## 2. 审查客户端独立性

- 客户端 CI 仅从 `Reims-Go` 源码检出完成前端构建、Go 检查和应用产物构建；运行时源码、编译工具链和运行时发布产物由运行时仓库管理，客户端自行发布应用并在虚拟机运行前下载、校验或导入兼容的独立运行时。
- 客户端通过约定的子进程接口和协议调用运行时，配置写入沿用 [`reims-ctl set`](design-guidelines.md#设计定位与配置原语)；需要新增命令、参数、字段或能力时在负责组件实现，并在客户端附上对应接口证据。
- 客户端 PR 须写明验证使用的运行时与最低要求；依赖新能力时优先读取运行时声明的能力或版本，在旧版、缺失运行时和不支持该能力的场景下明确禁用、提示或保留既有流程，用户默认仍走受支持的 `stable` 通道。
- 跨仓改动须按归属拆分 PR，客户端 PR 链接底层 PR、提交或运行时版本并列出合并顺序与兼容路径；临时依赖补丁由运行时仓库记录目标仓库、适用提交和退役条件。

## 3. PR 描述与合并检查

提交者按 [PR 模板](../.github/PULL_REQUEST_TEMPLATE.md) 填写描述，模板是描述结构的唯一来源。纯文档或纯客户端改动可将无关字段写为「不适用」。

- 变更说明写明用户可见行为、变更位置与责任仓库、上游证据（仓库、commit、文件及行号）、跨仓依赖（关联 PR、合并顺序、运行时要求）和旧版或缺失运行时的表现。
- 模型与编程工具申报按模板注释逐行填写，缺少申报的 PR 会被 [`pr-model.mjs`](../scripts/ci/pr-model.mjs) 直接关闭。
- 验证记录写明已通过的检查及运行时版本，以及待验证场景及其影响。

审查者在合并前核对以下各项。

- [ ] 差异中的客户端、内核、独立依赖和分发变更均已注明归属。跨仓实现已拆分并可追溯。
- [ ] 客户端能独立通过其 CI。行为变更已按影响验证 GUI、CLI 或两者的正常入口。
- [ ] 涉及默认值、配置迁移或插件行为时，已按[已有用户升级兼容性](#已有用户升级兼容性)核对升级后的实际行为。
- [ ] 底层或打包改动有负责仓库的验证证据。涉及运行时发布时，核对 `manifest.json` 中的来源提交、补丁与能力声明，以及相应的 [`alpha` 准入与 `stable` 冒烟要求](architecture.md#便携运行时与跨仓边界)。
- [ ] 上游行为已定位到对应提交和源码行号。真机或兼容性覆盖不足的场景标明「待验证」，合并前明确其对客户端发布和能力开放的影响。

### 已有用户升级兼容性

- 客户端或插件升级后，首次启动、读取旧配置及保存无关设置都必须保留已有用户设置的生效行为。按旧版实际语义处理显式配置、字段缺失或留空、继承系统设置和明确关闭。新增字段的默认值须区分全新安装和已有用户升级，迁移须保留用户原有选择及其生效范围。
- DNS、DoH、代理等影响请求去向的变更，必须保留原有的解析和转发路径。已有自定义 DNS 或代理须继续生效，原先跟随系统或未配置专用上游的用户须继续沿用原有行为。新的第三方上游或回退路径须经用户显式选择才可生效，即使相关插件已经启用。
- PR 须使用受支持旧版生成的配置或等效测试夹具，覆盖受影响的已配置、未配置和明确关闭状态。涉及插件时还须检查升级前已启用与未启用的状态。记录升级前后的生效行为和配置，网络变更同时核对正常路径和回退路径的实际请求目的地。全新安装的结果单独记录。

发现升级会静默覆盖已有配置，或因默认值、迁移或启用逻辑改变已有设置的生效行为时，须修复后才能合并。缺少受影响场景的升级验证时，须补齐验证后才能合并。

## 4. 自动审核

[PR Review](../.github/workflows/pr-review.yml) 在 PR 新建、重新打开、转为就绪或推送新提交时运行，覆盖来自 Fork 的 PR。非手动触发会跳过草稿 PR，提交说明包含 `[skip ci]`、`[ci skip]`、`[no ci]`、`[skip actions]` 或 `[actions skip]` 时也会跳过。管理员仍可通过手动触发审核。独立 GitHub App 以 `Comment` 类型提交 Review，审核建议供维护者参考，合并仍按本仓库的人工审查流程执行。

审核使用公开开源的 [OpenCodeReview v1.14.8](https://github.com/alibaba/open-code-review/tree/v1.14.8) Go CLI。它读取隔离工作区中的 PR 快照，通过只读文件、搜索和 Git 工具分析差异及关联代码。`.opencodereview/rule.json` 在保留上游语言规则的基础上加入本仓库的组件归属、运行时能力降级、已有用户升级和 UI 缺陷红线，并排除生成文件与锁文件。后台材料包含 PR 说明、Go 版本、最新主线漂移和历史未解决评审；有 `frontend/` 改动时同时提供产品与界面设计规范。

工作流从 `${{ github.workflow_sha }}` 检出审核脚本、规则和规范文档，不读取 PR 分支上的这些文件。PR 快照只检出到 Runner 临时目录，禁止 hooks、系统和全局 Git 配置，不执行 PR 中的脚本或构建命令。GitHub App token 通过短期 Git HTTP header 环境变量用于浅拉提交，OCR 子进程只获得隔离的 `HOME` / `XDG_*`、运行必需变量和 LLM 凭据。工作流不上传 artifact，也不使用外部持久化服务。

上一轮 bot Review 的 `reims-pr-review` marker 记录已审 `head_sha` 与 `base_sha`。线性推进且基线兼容时只审上次提交到当前提交的增量区间；首次审核、上一轮部分完成、force-push、rebase、无法证明祖先关系及手动重审均回退到 merge-base 起的完整 PR 区间。相同快照自动跳过重复审核。审核范围排除生成文件和锁文件后，按有效文件数与变更行数选择 low/medium effort、4/6 路并发和 400,000/1,200,000/3,000,000 tokens 的总预算。预算用尽或部分任务出错时，已完成部分仍会发布，并标明覆盖不完整。Actions 日志记录每次审核的实际 token 用量。

OCR 输出中的 `critical`、`high`、`medium` 且非 style/documentation 问题按严重度排序，单轮最多发布六条行内评论。每条先写触发条件和实际后果，再给出可核对的证据和简短修复方向。仅在定位或核对问题时引用代码名称，正文省略代码块。默认省略可一键应用的代码建议。无法锚定到 GitHub 当前 PR diff 的有效问题及超出数量的问题写入摘要，`low` 级发现不发布。GitHub 返回 422 时自动改为纯摘要 Review，保留全部已准备的意见。

发布前检查每条缺陷是否说明当前代码中的触发条件、可观察后果，以及已有保护为何无法阻止它。审核规则要求核对实际调用方、权限、掩码和事件过滤。影响本次合并且需要维护者明确约定的问题只在摘要展示。摘要分别显示审查覆盖、已报告缺陷和缺少必需字段的候选意见数。

自动代码审核与 CI 并行运行。Review 摘要只展示代码审查结果，CI 状态和合并条件由 GitHub 的检查列表与合并区展示。OCR 部分完成、存在失败任务、主线对照覆盖不全或 PR 文件列表截断时会标明覆盖限制。回复语言由 PR 正文去除代码块、引用和模板标题后的文字决定，含中文时使用中文，否则参考标题并使用英文。

工作流直接缓存并校验官方 Release 的单个静态二进制，不安装 Node 依赖或运行 `npm install`。全部外部 Action 固定到 commit SHA，workflow 顶层 `permissions` 为空。GitHub App 需要读取 Contents、写入 Pull requests，并仅安装到目标仓库。

在目标仓库的 **Settings → Secrets and variables → Actions** 配置以下项目。

| 类型 | 名称 | 值 |
| :--- | :--- | :--- |
| Secret | `OCR_APP_ID` | 独立审核 GitHub App 的 App ID。 |
| Secret | `OCR_APP_PRIVATE_KEY` | 独立审核 GitHub App 的私钥。 |
| Secret | `PR_REVIEW_LLM_KEY` | 模型 API Key。使用默认端点时填写 GLM Coding Plan 的 Key。 |
| Variable（可选） | `PR_REVIEW_BOT_LOGIN` | 覆盖 App 的 bot 登录名，格式为 `<app-slug>[bot]`。默认从签发令牌的 App 获取。 |
| Variable（可选） | `PR_REVIEW_LLM_BASE_URL` | HTTPS API Base URL，默认 `https://open.bigmodel.cn/api/anthropic`。脚本按协议补全 `/v1/messages`、`/chat/completions` 或 `/responses`，拒绝凭据、查询参数和非 HTTPS 地址。 |
| Variable（可选） | `PR_REVIEW_LLM_MODEL` | 模型 ID，默认 `glm-5.4`。 |
| Variable（可选） | `PR_REVIEW_LLM_PROTOCOL` | `anthropic`、`openai` 或 `openai-responses`，默认 `anthropic`。 |
| Variable（可选） | `PR_REVIEW_CODE_SUGGESTIONS` | 设为 `true` 时可在行内评论附上模型提供的替换代码。 |
| Variable（可选） | `PR_REVIEW_LLM_EXTRA_BODY` | 合并进模型请求的 JSON 对象，默认 `{"thinking":{"type":"disabled"}}`。 |

如果公开仓库的 Actions 事件策略阻止 `pull_request_target`，由仓库管理员在 **Settings → Actions → Policies** 为 `.github/workflows/pr-review.yml` 配置允许该事件的策略。[GitHub 事件策略文档](https://docs.github.com/en/actions/how-tos/administer/control-workflow-execution)

工作流合入默认分支并配置密钥后，可在 **Actions → PR Review → Run workflow** 输入一个开放 PR 的编号。手动重审始终使用完整 PR 区间并允许再次发布。缺少 LLM Key 时跳过，二进制校验、模型请求或发布失败时在 Actions 中显示失败。

## 5. Issue 自动化与定期代码诊断

### 自动分诊

[Issue Triage](../.github/workflows/issue-triage.yml) 在 Issue 新建时运行一次。它提示报告者补充信息，列出疑似重复和路线图中的相关计划，并说明问题或功能是否更适合上游引擎或插件。没有可补充的内容时不评论。

- 模型没有工具，只返回固定的分类值和 Issue 编号。评论全部使用脚本内的固定文案，Issue 中的文字不会进入评论。
- 维护者创建的 Issue、带 `roadmap` 或 `official` 标签的 Issue 以及机器人创建的 Issue 不送审。其他路线图 Issue 只提供编号和标题，供查重使用。
- 垃圾信息、钓鱼、恶意下载和针对 AI 的注入内容，须由模型引用原文并经两次独立判断一致，才会关闭并添加 `invalid` 标签。判断不一致或作者有已合并的贡献时，只在 Actions 中提醒维护者。
- 需要补充信息的 Issue 会添加 `question` 标签。

### 定期代码诊断

[Code Diagnosis](../.github/workflows/code-diagnosis.yml) 在北京时间每周一和周四 2 点扫描 `main` 的一个代码区域，各区域依次轮换。扫描只读取仓库代码，不读取 Issue 和评论。

- 问题须引用文件中真实存在的代码，并经模型二次复核，才会创建 Issue。每次最多创建两个，未关闭的诊断 Issue 达到六个时暂停。
- 涉及安全的问题不公开，只在 Actions 中提示数量和代码区域。
- 移动或重命名代码目录时，同步更新 [`code-diagnosis.mjs`](../scripts/ci/code-diagnosis.mjs) 中的区域列表。

### 配置与手动运行

两个工作流沿用 [PR 自动审核](#4-自动审核) 的模型密钥和变量，仅支持 `anthropic` 协议。两者都可以在 Actions 页面手动运行，默认只输出结果，勾选 `publish` 后才会发布。
