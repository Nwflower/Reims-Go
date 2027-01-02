# 工作原理与规格

[English](./ARCHITECTURE.md)

## 组成

```text
Reims-Go 桌面客户端 / CLI（Go + Wails + 插件宿主）
├─▶ 镜像与引导组装链路
│    ├─▶ 直连 Apple 目录下载（离线安装包 / 恢复镜像）
│    └─▶ 纯 Go 原生构建 OpenCore ESP（锁定 Lilu + VirtualSMC，零 Apple 文件）
└─▶ FyRun 运行时（Rust WHPX Q35 VMM，JSON-lines 控制面 RPC）
     ├─▶ OVMF UEFI → OpenCore → macOS XNU（x86-64）
     ├─▶ NVMe（系统盘 / OpenCore / 安装盘 / Guest Tools）+ xHCI + USB UAC
     ├─▶ VirtIO-Net（内置用户态 NAT / DHCP / DNS 或 Npcap 二层桥接）
     ├─▶ ReimsGraphics PCI → reims_vgpu_c（Metal → Vulkan）→ 宿主显卡
     └─▶ Guest Tools（10.0.2.2 网关：剪贴板、WebDAV 共享、拖拽与输入法）
```

运行时边界见 [macos-runtime-boundary.md](./macos-runtime-boundary.md)，插件启动约定见 [plugin-launch.md](./plugin-launch.md)，设计决策见[架构决策索引](./adr/README.md)。

## 技术规格

| 项目 | 规格与能力 |
| --- | --- |
| **客体系统** | macOS Tahoe 26（Windows x64 上运行 x86-64 客体）。Windows x64 的 ARM64 客体为[预览版](./arm64-preview.md)；Apple 芯片 Mac 实验版运行原生 ARM64 客体 |
| **虚拟化引擎** | Windows x64 使用 FyRun（Rust WHPX Q35 VMM）；Apple 芯片 Mac 使用 Nivfold（`Virtualization.framework`）；Arch Linux x86_64 提供 KVM 实验构建 |
| **图形与计算** | [reims-vgpu](https://github.com/steelbrain/reims-vgpu) 将客体 Metal 调用转译为宿主 Vulkan（NVIDIA RTX 已验证；FyRun 下没有软件渲染回退） |
| **显示** | 自动推荐最高 5K HiDPI 分辨率（`5120×2880` / `5120×3200`）、无边框全屏、窗口纵横比锁定 |
| **引导方式** | 纯 Go 原生组装 OpenCore ESP，锁定官方 `Lilu` 与 `VirtualSMC` 版本，零 Apple OSK 字面量 |
| **存储** | 多控制器 NVMe（系统盘、OpenCore、安装镜像、Guest Tools）、QCOW2 / RAW、秒级 CoW 克隆、恢复点、扩容与压缩 |
| **网络** | 内置用户态 NAT（DHCP、自动发现 Windows 活动网卡 DNS、本机环回 TCP/SSH 端口转发）与可选 Npcap 二层桥接 |
| **音频与输入** | USB UAC 音频播放、xHCI 键盘与绝对坐标触控板指针、Windows 输入法文字转发 |
| **宿主互通** | Guest Tools 双向剪贴板、WebDAV 共享文件夹（`ReimsShare`）、拖拽传文件、SSH 与 VS Code Remote-SSH |
| **控制与扩展** | Wails 桌面界面、系统托盘、完整命令行（[`CLI.zh-CN.md`](./CLI.zh-CN.md)）与插件生态（[`pkg/pluginproto`](../pkg/pluginproto)） |
