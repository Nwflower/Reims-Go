# 常见问题

[English](./FAQ.md)

## 在非 Apple 电脑上运行 macOS 合法吗？

macOS 许可协议只允许在 Apple 硬件上虚拟化，请自行确认你的使用方式是否合规。Reims-Go 不分发任何 Apple 文件，系统安装包由你的电脑直接从 Apple 下载。

## exe 被 Windows SmartScreen 拦截怎么办？

程序暂未做代码签名。请先用 Releases 页的 `SHA256SUMS.txt` 校验文件，再点「更多信息」→「仍要运行」。

## 需要管理员权限吗？会收集数据吗？

日常使用不需要。开启 Windows 虚拟化等系统功能、安装 Npcap 时会请求管理员授权。

应用不收集使用统计。它会连接 Apple、GitHub 和插件市场；如果你启用 GitHub 加速、加密 DNS 或下载其他系统镜像，也会连接对应的服务。

## 应用打不开或启动异常怎么办？

先用 `reims-go --safe-mode` 跳过插件启动。仍有问题时，请带上 `reims-go doctor` 的输出提交 [Issue](https://github.com/Nwflower/Reims-Go/issues)。

## 如何卸载？

从系统托盘退出，然后删除 `reims-go.exe`、你选择的数据目录和 `%APPDATA%\reims-go`。**数据目录里有你的虚拟机，删除后无法恢复。** 已开启的 Windows 虚拟化功能不会自动关闭。

## 免责声明

- 本项目按「现状」提供，不附带任何明示或默示的担保，包括适销性、特定用途适用性与不侵权担保。
- 更改系统虚拟化设置、操作虚拟磁盘和迁移虚拟机都有风险，请提前备份。
- 本项目与 Apple、Microsoft 及 reims-vgpu 项目均无隶属或背书关系。macOS 是 Apple Inc. 的商标。
- 本仓库不包含也不分发 Apple 二进制文件、macOS 系统文件或 OSK 密钥。是否符合 Apple 软件许可协议，由你自行确认。
