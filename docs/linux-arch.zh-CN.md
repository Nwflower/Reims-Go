# 在 Arch Linux 上运行 Reims-Go

本文适用于任意 Arch Linux x86_64 主机，也包括软件包名称与官方仓库一致的 Arch 衍生发行版。Linux ARM64 不是受支持的宿主。

Linux 客户端从本仓库构建，目前没有已发布的 Linux 桌面安装包。便携 Linux 运行时也尚未发布，因此 `runtime fetch` 会返回 `Linux runtime not published`。启动虚拟机前，须先导入可信的本地 `linux-x86_64` 运行时归档。系统自带的 QEMU 不能顶替该运行时。

已有一台 Arch x86_64 KVM 主机完成客户端构建、Intel macOS 客体启动和 NAT 联网。其他处理器、显卡和 Arch 安装仍待验证。

## 主机条件

- Arch Linux x86_64
- 固件中已开启处理器虚拟化（Intel VT-x 或 AMD SVM）
- 存在 `/dev/kvm`，且当前用户可读写
- 用于加速客体的显卡已安装 Vulkan 驱动
- 数据目录所在挂载点有足够空间且当前用户可写

## 安装软件包

构建工具和桌面客户端：

```sh
sudo pacman -S --needed base-devel gcc pkgconf go nodejs pnpm gtk3 webkit2gtk-4.1 libsecret
```

Linux 构建直接使用 Go、pnpm 和 WebKitGTK，不需要 Wails CLI。Go 需 1.27.5 或更新，Node.js 需 22 或更新，pnpm 需 10 或更新。

便携 QEMU 运行时从宿主加载的库：

```sh
sudo pacman -S --needed gtk3 glib2 libepoxy pixman libpng gnutls libusb libseccomp alsa-lib libpulse libpipewire libjpeg-turbo opus vulkan-icd-loader mesa libdrm zstd systemd-libs
```

`spice`、`libslirp` 和 `dtc` 随便携运行时提供，不要用发行版 QEMU 替换该运行时。

安装对应显卡的 Vulkan 驱动：

```sh
# Intel
sudo pacman -S --needed vulkan-intel
# AMD
sudo pacman -S --needed vulkan-radeon
# NVIDIA 闭源驱动
sudo pacman -S --needed nvidia-utils
```

当桌面会话总线提供 Secret Service（如 `gnome-keyring` 或 `kwallet`）时，插件凭据主密钥由系统密钥环托管；若首次配置时无会话总线，客户端会在用户配置目录保存本地回退密钥。

## 开启 KVM 权限

确认固件虚拟化与设备节点：

```sh
lscpu | grep -i virtualization
ls -l /dev/kvm
```

若缺少 `/dev/kvm`，加载对应内核模块后再检查：

```sh
sudo modprobe kvm_intel   # Intel
sudo modprobe kvm_amd     # AMD
```

若设备存在但当前用户无权限打开：

```sh
sudo usermod -aG kvm "$USER"
```

注销并重新登录，运行 `id` 确认已包含 `kvm` 组。重新登录前 `doctor` 会提示权限不足。

## 构建并启动客户端

在仓库根目录执行：

```sh
node scripts/build-linux.mjs
.debug/runs/linux-client/reims-go doctor
.debug/runs/linux-client/reims-go
```

## 导入本地 Linux 运行时

在官方 Linux 运行时发布前，可通过首次设置、宿主页或命令行导入可信的本地 `linux-x86_64` 归档到用户数据目录：

```sh
.debug/runs/linux-client/reims-go runtime install /path/to/reims-runtime-linux-x64-<commit>.tar.zst
```

## 说明与当前限制

- 客体网络使用 QEMU 用户态 NAT（macOS 识别为以太网）；按虚拟机选择的物理出口桥接仍仅支持 Windows。
- Linux 客户端更新保持手动。
- Linux 自动安装本地 OCR 暂未包含，完整无人值守自动安装仍待验证。
