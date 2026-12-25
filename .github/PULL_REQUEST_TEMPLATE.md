## 变更说明

- 用户可观察的行为变化
- 变更位置与责任仓库，附上游证据（仓库、commit、文件及行号；纯本仓改动可填无）
- 跨仓依赖：关联 PR、合并顺序与运行时要求（无跨仓依赖可填无）
- 旧版或缺失运行时下的兼容与降级表现（不涉及运行时可填不适用）

## 开发环境声明（模型与工具）

> 本节不用于收集或评判底层模型，仅用于确认 PR 来自人类开发环境或具备上下文感知的 coding harness（能够读取仓库规范并知晓自身所运行的模型与工具）。

<!-- 请在正文逐行填写，不要放在代码块或 HTML 注释内：
- 使用 AI / coding harness 时：
  model: 提供方/模型名称（人类可读名即可，例如 model: anthropic/Claude Sonnet 或 model: openai/GPT-5）
  tool: 编程工具或 harness 名称（例如 tool: Claude Code、tool: Codex、tool: Cursor、tool: T3 Code；兼容旧的 agent: 写法）
- 纯人工编写（未使用 AI）时：
  model: none
  tool: 编辑器或 IDE 名称（例如 tool: VS Code、tool: GoLand） -->

## 验证记录

- 已通过的测试命令与实测运行时版本
- 尚未覆盖的真机或硬件组合（请标明「待验证」及影响范围）

## 合并前核对

- [ ] 改动归属清晰，跨仓实现已按职责拆分并附上游源码或提交依据
- [ ] 涉及默认值、配置迁移或插件行为时，已验证已有用户升级兼容性（不静默覆盖既有配置、DNS/DoH/代理或插件启停状态）
- [ ] `node scripts/debug/check.mjs`、`node scripts/changelog.mjs check` 与 `node scripts/test.mjs ci` 通过
- [ ] 面向用户或集成方的变化已写入 `.github/changes/<slug>.json`（纯内部重构无需添加）
