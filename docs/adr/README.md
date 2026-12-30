# 架构决策

本文件由 `node scripts/docs/adr-index.mjs` 从各决策文件生成，勿手改。

每条决策记一个方向，正文包含背景、决定、后果与重审条件；编号永久固定且不复用，代码注释按 `D<n>` 引用。

| 编号 | 决策 | 取代 |
| --- | --- | --- |
| [D1](D1-adr-and-file-stop-line.md) | 架构决策门槛与 750 行文件停机线 |  |
| [D3](D3-driver-image-runtime-generalization.md) | 客体驱动、自动装机与多类型运行时的泛化边界 |  |
| [D5](D5-public-zero-dep-primitives.md) | 零业务依赖基础原语的公开包边界 |  |
| [D6](D6-host-capabilities.md) | 宿主能力、虚拟机操作与客体行为分层 |  |
| [D7](D7-windows-multi-backend-virtualization.md) | Windows 多虚拟化后端分层与官方介质策略 |  |
| [D8](D8-unified-core-ephemeral-ui-and-reims-host.md) | 桌面 Core 与按需 UI 解耦、原生监督独立及 `reims-host` 制品分层 |  |
| [D9](D9-vm-use-and-guest-tools-continuity.md) | VM Use 低延迟交互与 Guest Tools 双模式互联边界 |  |

## 作废的编号

D2（作废，无取代）、D4（作废，无取代）。
