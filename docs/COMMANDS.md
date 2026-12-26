# 仓库命令参考

本表由 `node scripts/docs/commands.mjs` 生成与校验，勿手改标记区间。

<!-- commands:start -->
| 命令 | 用途 |
| --- | --- |
| `node scripts/lint.mjs` | 运行全仓库只读静态门禁（Go archtest、前端卫生、契约、文档/ADR/引用与重复代码检测） |
| `node scripts/test.mjs --help` | 查看分层测试入口（quick/ci/release/webview2/applevz） |
| `node scripts/debug/check.mjs` | 校验 `.debug/` 工作区卫生与当前工作树的持久文档链接、锚点与术语 |
| `node scripts/debug/work.mjs --help` | 管理 `.debug/work/` 跨会话工单（new/start/verify/review/close/gc） |
| `node scripts/debug/tmp.mjs --help` | 创建、运行或回收 `.debug/tmp/` 带属主记录的临时会话目录 |
| `node scripts/debug/worktree.mjs` | 在 `.debug/worktrees/` 下创建或安全移除带脏检查的临时工作树 |
| `node scripts/docs/adr-index.mjs [write|check]` | 从 `docs/adr/D*.md` 与 `retired.txt` 生成或校验 ADR 索引 |
| `node scripts/docs/commands.mjs [write|check]` | 生成或校验 `docs/COMMANDS.md` 受维护命令表 |
| `node scripts/changelog.mjs check|preview|prepare` | 校验 `.github/changes/` 变更片段与 `CHANGELOG.md` 或准备发版归档 |
| `node scripts/build-linux.mjs` | 构建并校验 Linux x86_64 原生客户端 |
| `node scripts/build-macos.mjs [--runtime <path>]` | 构建并校验 Apple Silicon 原生 macOS 客户端 |
| `node scripts/build-linux-sidecars.mjs` | 构建 Windows x64 WSL/Linux/Android L3 Sidecar 插件到 `.debug/runs/linux-sidecars` |
| `node scripts/check-nivfold.mjs <helper>` | 校验 Apple Virtualization 运行时 helper 协议探针输出 |
| `go test ./internal/archtest` | 运行 Go 跨平台 AST 架构守卫、分层 DAG 与包/文件预算检查 |
| `pnpm --dir frontend run build` | 执行前端类型检查、Vite 打包、UI 契约写入与 dist 压缩 |
| `node frontend/scripts/check-ui-contract.mjs [--check|--write]` | 校验（默认只读）或生成 `ui-contract.json` 与 `bridge-contract.json` |
<!-- commands:end -->
