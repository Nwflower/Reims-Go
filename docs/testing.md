# 测试

在仓库根目录运行。测试入口需要 Node.js 22+。前端测试首次运行前执行 `pnpm --dir frontend install --frozen-lockfile`。

| 场景 | 命令 | 验证内容 |
| :--- | :--- | :--- |
| 改动一个或几个 Go 包 | `node scripts/test.mjs quick go ./internal/app ./internal/qmp` | 指定包的测试，可命中 Go 缓存 |
| 改动前端 | `node scripts/test.mjs quick frontend` | 界面逻辑、国际化、架构约束和静态检查 |
| 改动持久化或升级 | `node scripts/test.mjs quick storage` | 配置和数据目录、迁移及插件状态存储，使用真实临时文件 |
| 改动调试工具 | `node scripts/test.mjs quick tooling` | 临时目录和工单工具自测 |
| 改动 GitHub 自动化脚本 | `node scripts/test.mjs quick automation` | `scripts/ci/` 下 PR 审核、Issue 分诊、代码诊断和申报校验脚本的自测 |
| 跨模块改动或提 PR | `node scripts/test.mjs ci` | 前端测试和类型检查、`internal/`、`pkg/`、`scripts/` 下的 Go 测试与 vet、调试工具自测、GitHub 自动化脚本自测 |
| 核对发布候选 | `node scripts/test.mjs release` | 使用 `desktop,production` 构建标签运行同一套 Go 检查，禁用测试结果缓存并随机化用例顺序 |
| Windows 桌面冒烟 | `node scripts/test.mjs webview2 build/bin/reims-go.exe` | 启动已构建的客户端，在真实 WebView2 中完成首启数据目录设置 |
| Apple 芯片 Mac 构建 | `node scripts/build-macos.mjs` | 独立构建桌面端。`--runtime` 可接入已构建并签名的 Nivfold |
| Mac 客户端运行时契约检查 | `node scripts/test.mjs applevz .debug/runs/macos-client/nivfold` | 无系统镜像地检查 Nivfold 签名、协议、宿主能力和空实例状态。运行器内部套接字和安装取消测试在 Nivfold 仓库执行 |

GitHub CI 额外检查变更日志、工作区纪律、前端生产打包、Windows GUI 可执行文件的 `version` 输出与 WebView2 首启。滚动开发版检查推送到 `main` 的最新提交消息的第一行，包含 `#` 且不包含 `docs`（忽略大小写）时才复用该提交的 CI 测试自动构建。自动构建跳过有多个父提交的合并提交及纯文档推送。手动构建会跑 CI 测试并冒烟。带版本标签的发布与每日 Alpha 先跑发布候选测试，再对待发布的 EXE 运行桌面冒烟。两个发布流程都在上传前验证实际 EXE 的版本、ZIP 内的文件和 SHA-256 校验和。

桌面冒烟需要已安装 WebView2 Runtime 的 Windows 桌面会话。测试通过 Windows UI Automation 填入独立的数据目录、点击继续，检查配置和目录指针落盘，并等待运行时设置页渲染。每次运行使用独立的 WebView2 配置目录。失败时，测试入口打印保留的目录，应用日志在其中的 `app.log`。

## 并发和速度

每次调用在 `.debug/tmp/` 创建独立的运行目录。Go 编译临时文件、测试夹具和应用状态都写入该目录，成功后清理，失败时保留路径。测试进程共享 `.debug/cache/` 下的 Go 构建缓存。新建监听服务应让 OS 分配端口，原生窗口等系统级资源也需要使用每次运行独有的标识。

Go 包并发默认为可用 CPU 数与 4 的较小值，每个包的运行上限为 5 分钟。多个 Agent 同时跑 Go 套件时，可通过 `REIMS_TEST_JOBS` 分配预算，例如 PowerShell 中用 `$env:REIMS_TEST_JOBS = '2'`。依赖安装和生成生产包由工作流单独执行。同一工作树需要同时生成产物时，为每个构建使用独立工作树。

## 覆盖和后续改进

- 前端测试直接加载生产模块验证任务排序和过期事件。涉及界面交互时优先覆盖用户可观察的状态切换，不按源码行或正则截取组件源码执行。
- Go 单包测试验证领域规则，跨层测试保留桌面桥接、控制套接字、本地 HTTP、子进程与数据迁移等真实接口用例。异步用例通过完成信号控制时序，超时只用于报告卡死。
- 存储层测试使用真实临时目录验证配置、目录锁、版本升级、插件状态备份与损坏恢复。
- 依赖真实便携运行时、磁盘工具、引导镜像与安装包的集成用例仅在传入对应的 `REIMS_GO_TEST_*` 环境变量时运行，常规档位自动跳过。改动涉及虚拟机运行或磁盘操作时须在对应宿主实测。Mac 原生后端的完整冒烟需使用数据目录外的本地 Apple `.ipsw`，验证安装、首次启动、重新显示窗口和正常关机。执行客体图形安装向导前必须确认。
