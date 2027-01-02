# 从源码构建

[English](./BUILD.md)

## Windows x64

准备 Go 1.27.5+、Node.js 22、pnpm 10 和 [Wails CLI](https://wails.io/docs/gettingstarted/installation) v2.17.1，在仓库根目录运行 `wails build`，产物位于 `build\bin\reims-go.exe`。

## Apple 芯片 Mac（实验版）

Mac 端使用独立的 Nivfold 运行器（`Virtualization.framework`），不依赖 Windows 运行时。先在同级检出的 `nivfold` 仓库运行 `sh build.sh`（构建需带 Swift 6 的 Xcode，运行需 macOS 13+），再构建客户端：

```sh
node scripts/build-macos.mjs --runtime ../nivfold/.debug/runs/nivfold/nivfold
.debug/runs/macos-client/reims-go doctor
.debug/runs/macos-client/reims-go
```

只重编客户端时可省略 `--runtime`（脚本会校验 ARM64 架构、版本与本地签名，并保留已有运行器）。Mac 插件机密使用当前用户钥匙串的 `keychain:v1:`（AES-256-GCM），Windows 沿用 DPAPI（`dpapi:v1:`）。可通过界面或命令行使用 `.ipsw` 恢复镜像创建原生 ARM64 虚拟机：

```sh
client=.debug/runs/macos-client/reims-go
"$client" vm create --ipsw /absolute/path/to/Restore.ipsw mac-test
"$client" vm start mac-test
```

原生后端不能打开 Windows 创建的 x86-64 虚拟机，目前暂不支持快照、挂起、恢复点、共享文件夹或 Reims vGPU。

## Arch Linux x86_64（实验版）

按 [`linux-arch.zh-CN.md`](./linux-arch.zh-CN.md) 安装官方软件包并启用 KVM，无需 Wails CLI 即可构建：

```sh
node scripts/build-linux.mjs
.debug/runs/linux-client/reims-go doctor
.debug/runs/linux-client/reims-go
```

在线 `runtime fetch` 暂未发布 Linux 归档，启动虚拟机前需导入可信的本地 `linux-x86_64` 运行时包。

## 运行测试

运行 `node scripts/test.mjs ci` 执行前端、Go、Darwin 文件系统与模拟驱动测试；在 macOS 上可加 `REIMS_TEST_KEYCHAIN=1` 覆盖钥匙串测试，或运行 `node scripts/test.mjs applevz .debug/runs/macos-client/nivfold` 校验已构建的运行器。

### x86 macOS 发版验收清单

- [ ] 打包 Q35 时用 `-VGpuRepo` 和 `-VGpuCommit` 指定本地 reims-go/reims-vgpu 仓库和构建图形 DLL 的完整干净提交，核对 `share/x86` 的显卡驱动和来源说明。
- [ ] 新建和迁移的虚拟机都要进入已安装的 macOS 桌面，运行 `system_profiler SPDisplaysDataType` 确认支持 Metal。播放动画或滚动窗口，确认宿主 GPU 收到命令缓冲，再重启复测。仅进入恢复界面无法验证 Metal。
