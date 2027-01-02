<p align="center">
  <a href="./README.md">English</a> · <strong>简体中文</strong>
</p>

<p align="center">
  <a href="https://reims.dev/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="./.github/readme/banner-dark.svg" />
      <img src="./.github/readme/banner-light.svg" width="440" alt="Reims-Go" />
    </picture>
  </a>
</p>

<p align="center">
  <strong>在 Windows 电脑上运行 macOS 虚拟机。</strong>
</p>

<p align="center">
  <a href="https://github.com/Nwflower/Reims-Go/releases/latest"><img src="https://img.shields.io/github/v/release/Nwflower/Reims-Go?style=flat-square&label=release&color=3b8cff&labelColor=1f2433" alt="最新版本" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-3b8cff?style=flat-square&labelColor=1f2433" alt="许可证 Apache-2.0" /></a>
  <a href="https://discord.gg/Tj682rW5rS"><img src="https://img.shields.io/badge/Discord-加入-3b8cff?style=flat-square&logo=discord&logoColor=white&labelColor=1f2433" alt="Discord" /></a>
  <a href="https://qm.qq.com/q/TBmRJlVbSo"><img src="https://img.shields.io/badge/QQ%20群-1136042744-3b8cff?style=flat-square&logo=qq&logoColor=white&labelColor=1f2433" alt="QQ 交流群 1136042744" /></a>
</p>

<p align="center">
  <a href="https://trendshift.io/repositories/385884?utm_source=trendshift-badge&amp;utm_medium=badge&amp;utm_campaign=badge-trendshift-385884" target="_blank" rel="noopener noreferrer"><img src="https://trendshift.io/api/badge/trendshift/repositories/385884/daily?language=Go" alt="Nwflower%2FReims-Go | Trendshift" width="250" height="55" /></a>
</p>

<p align="center">
  <a href="./.github/readme/macos-desktop.webp">
    <img src="./.github/readme/hero-mockup.webp" width="100%" alt="在 Windows 电脑上通过 Reims-Go 运行的 macOS Tahoe 26 桌面" />
  </a>
</p>

<p align="center">
  <a href="https://github.com/Nwflower/Reims-Go/releases/latest"><img src="https://img.shields.io/badge/下载-Windows%20x64-3b8cff?style=for-the-badge&logo=github&logoColor=white&labelColor=1f2433" alt="从 GitHub Releases 下载" /></a>
</p>

## 配置要求

| | 要求 |
| --- | --- |
| **系统** | 64 位 Windows 10 或 11，已在 BIOS 中开启硬件虚拟化 |
| **显卡** | 支持 Vulkan 的独立显卡。 |
| **内存** | 16 GB 或以上 |
| **硬盘** | 非系统盘至少 150 GB 可用空间 |

目前主要在 macOS Tahoe 26 上测试。使用前请阅读[免责声明](./docs/FAQ.zh-CN.md#免责声明)。

## 快速开始

1. [下载](https://github.com/Nwflower/Reims-Go/releases/latest)并运行 exe，按引导完成准备。
2. 点 **+**，选「离线安装包」，从 Apple 下载 macOS。
3. 启动虚拟机，点键盘图标开始安装。看到「设置助理」后，点「退出恢复模式」。
4. 在 Guest Tools 一行点「安装…」，按提示连通剪贴板和文件。

已有旧版创建的虚拟机，请先看[迁移说明](./docs/MIGRATION.zh-CN.md)。

## 亮点

**显卡加速**：macOS 的 Metal 图形由 [reims-vgpu](https://github.com/steelbrain/reims-vgpu) 转换为 Vulkan，交给你的独立显卡执行。

**装机不用敲命令**：下载、引导盘和磁盘都自动准备好，你只需要点几下。

**和 Windows 互通**：两边共用剪贴板和文件夹，文件可以直接拖进虚拟机，也能用 Windows 输入法打中文。

## 支持状态

✅ 支持　🟡 部分支持或待验证　❌ 暂不支持

| | 功能 | 说明 |
| :---: | --- | --- |
| ✅ | 和 Windows 互传文件、共用剪贴板 | 拖拽或共享文件夹，需安装 Guest Tools |
| 🟡 | Apple 账户、iCloud、App Store、iMessage | 有用户反馈可用，[新注册的账户可能受限](https://github.com/Nwflower/Reims-Go/issues/397) |
| ❌ | 隔空投送、iPhone 镜像 | [虚拟机没有 Apple 无线网卡](https://github.com/Nwflower/Reims-Go/issues/150)，传文件可用共享文件夹 |
| ❌ | Wi-Fi、蓝牙 | 可以正常上网，但 macOS 里显示为有线网络 |
| ❌ | USB 直通，包括连接 iPhone | FyRun 尚未支持，[进展](https://github.com/Nwflower/Reims-Go/issues/31) |
| ❌ | 摄像头 | [进展](https://github.com/Nwflower/Reims-Go/issues/145) |
| 🟡 | 声音与麦克风 | 声音可用，麦克风待验证 |
| 🟡 | 视频播放 | [部分网页视频闪屏](https://github.com/Nwflower/Reims-Go/issues/471)，[Apple TV 黑屏](https://github.com/Nwflower/Reims-Go/issues/393) |
| 🟡 | 只支持 Apple 芯片的应用 | 需使用 [ARM64 macOS 预览版](./docs/arm64-preview.md) |
| 🟡 | AMD、Intel 显卡 | 尚未充分测试 |
| 🟡 | 挂起与恢复、桥接网络 | 待验证 |
| ❌ | 多显示器 | 目前只有一个虚拟显示器 |

## 更多

[使用文档](https://reims.dev/docs/quick-start) · [常见问题](./docs/FAQ.zh-CN.md) · [旧虚拟机迁移](./docs/MIGRATION.zh-CN.md) · [命令行](./docs/CLI.zh-CN.md) · [从源码构建](./docs/BUILD.zh-CN.md) · [工作原理](./docs/ARCHITECTURE.zh-CN.md) · [插件](https://reims.dev/plugins) · [更新日志](./CHANGELOG.md)

关于本地数据保存与联网行为，见[隐私政策](./PRIVACY.zh-CN.md)。

遇到问题请提交 [Issue](https://github.com/Nwflower/Reims-Go/issues)，或到上方的 Discord、QQ 群交流。友链：[LINUX DO](https://linux.do/)。

## 许可与致谢

[Apache-2.0](./LICENSE)，第三方组件见 [NOTICE](./NOTICE.md)。本项目与 Apple 无关，也不分发任何 Apple 文件。

感谢 [reims-vgpu](https://github.com/steelbrain/reims-vgpu)、[OpenCore](https://github.com/acidanthera/OpenCorePkg)、[Lilu](https://github.com/acidanthera/Lilu)、[VirtualSMC](https://github.com/acidanthera/VirtualSMC)、[QEMU](https://www.qemu.org/) 和 [Wails](https://wails.io/)。

## Star History

<a href="https://www.star-history.com/#Nwflower/Reims-Go&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Nwflower/Reims-Go&type=Date&theme=dark" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=Nwflower/Reims-Go&type=Date" />
  </picture>
</a>
