# AGENTS.md

可由编译、类型、静态检查与测试强制的规则不再赘述，以 `node scripts/lint.mjs`、`node scripts/test.mjs --help`、`node scripts/debug/check.mjs` 与 `go test ./internal/archtest` 为准。完整命令见 [命令参考](docs/COMMANDS.md)，方向性决策见 [架构决策索引](docs/adr/README.md)。

1. 提权开启系统虚拟化、重启 Windows、执行客体图形安装向导、向上游提 PR、晋升 `stable` 运行时须由人确认；未经真机实测的结论须标明「待验证」。
2. 便携运行时、镜像与虚拟磁盘只存用户数据目录；临时脚本与运行产物只写 `.debug/`，禁止命令行内联多行脚本。`.debug/` 顶层只允许 `tmp`、`work`、`cache`、`runs`、`worktrees` 五个目录：一次性脚本与试验通过 `node scripts/debug/tmp.mjs run <label> -- <命令>` 或 `tmp.mjs new <label>` 获取带属主记录的目录，需跨会话保留的日志或构建产物放 `.debug/runs/<名称>/`，禁止直接向 `.debug/` 或 `.debug/tmp/` 根目录写散文件。
3. 小修改、只读检查与一次性试验不建工单；仅在需要跨会话恢复、交接或持续验收证据时使用 `node scripts/debug/work.mjs` 建单。多会话共用工作树时只暂存本任务改动的文件，禁止 `git add -A` 或回退、覆盖其他会话的未提交改动；交付前运行 `node scripts/lint.mjs` 与 `node scripts/debug/check.mjs`。
4. 跨仓改动按归属拆分（客户端归本仓，显卡/QEMU/运行时打包归对应运行时仓库）；依赖新运行时能力必须探测能力并在旧版或缺失运行时下干净降级。
5. 涉及默认配置、迁移、DNS/DoH/代理或插件启停时，必须区分全新安装与已有用户升级，禁止静默覆盖既有用户选择。
6. 面向用户或集成方的变化写入 `.github/changes/<slug>.json`（条目正文不得出现内部 ADR 编号）；新 PR 按 [PR 模板](.github/PULL_REQUEST_TEMPLATE.md) 如实申报模型与工具。
7. 扩展宿主设施与驱动能力时参阅 [D6](docs/adr/D6-host-capabilities.md) 和 [D3](docs/adr/D3-driver-image-runtime-generalization.md)。
