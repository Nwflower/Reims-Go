# 更新日志编写与发布

[`CHANGELOG.md`](../CHANGELOG.md) 保存已编入版本的客户端变更，也是 GitHub Release 说明的正文来源。待发布的条目随改动提交到仓库根目录的 `changes/`。便携运行时 `runtime-*` 在对应的运行时 Release 中记录。客户端条目只在需要时写明它依赖的运行时版本。

## 写入待发布条目

每项值得告知用户或集成方的变化写一个 `changes/<slug>.json`，文件名用小写英文和连字符。将同一行为涉及的多个提交合为一条。内部重构、纯格式调整和日常依赖更新留在提交记录中。

```json
{
  "group": "fixes",
  "order": 0,
  "authors": ["Nwflower"],
  "zh": "虚拟机停止后立即更新状态。",
  "en": "Update the VM status as soon as it stops."
}
```

| `group` | 中文 | English | 收录内容 |
| :--- | :--- | :--- | :--- |
| `new` | 新增功能 | New Features | 新增能力、操作或公开接口 |
| `improvements` | 体验优化 | Improvements | 已有功能的流程、性能、默认值或兼容性变化 |
| `fixes` | 问题修复 | Bug Fixes | 修复的症状及发生条件 |
| `security` | 安全 | Security | 权限边界、校验、数据保护或安全相关修补 |
| `removals` | 移除 | Removals | 停用的功能、配置或接口，附替代方式或迁移影响 |
| `chores` | 其他变更 | Chores | 影响贡献者、集成方或分发的测试、构建、许可证等变化 |

分组按表中顺序显示，空组省略。`order` 是组内排序使用的非负整数，数字小的在前，同值按文件名排序。中英文条目一一对应，使用相同的顺序。

- 每种语言各写一行。直接写发生了什么，以及受影响的操作或条件。用独立条目表达不同的用户变化。
- 记录升级、回滚、兼容性或安全相关的前提。涉及配置、命令、版本号时用行内代码，展示名称沿用界面用词。
- 依据目标标签、PR 或实际变更核实事实。把有用的 PR 或 Issue 链接放在正文末尾，中英两段使用同样的引用。
- `authors` 填实际贡献该条改动的 GitHub 用户名，多人贡献按顺序列出。通过 PR 和提交记录核实作者，Issue 报告者和合并操作者只有实际贡献该改动时才列入。渲染脚本在两种语言的条目末尾追加相同的 GitHub 作者链接。
- 正文使用平铺条目，省去类别前缀、宣传表述和内部实现细节。冒号仅用于行内代码或链接地址。

## 检查和编入版本

1. `node scripts/changelog.mjs check` 检查片段和历史版本格式。CI 运行同一检查。
2. `node scripts/changelog.mjs preview` 输出待发布的双语预览。
3. 确定正式版版本及日期后，运行 `node scripts/changelog.mjs prepare vX.Y.Z --date YYYY-MM-DD`。命令将片段写入新版本，随后清理已写入的片段。清理中途失败时，可使用相同版本和日期重试。
4. 审阅归档后的变更和片段删除，再按正常发布流程提交与打标签。[`scripts/build-release-notes.ps1`](../scripts/build-release-notes.ps1) 按标签抽取正文，加入下载与版本对比说明。Alpha 和滚动 Dev 使用提交摘要，待发布片段留到正式版统一编入。

版本标题使用 `## vX.Y.Z — YYYY-MM-DD`，最新版本在前。每节提供中文及英文跳转，按固定分组记录本次变化。历史版本的勘误直接修正在对应版本。
