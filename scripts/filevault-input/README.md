# FileVault 开机输入镜像构建

开启 FileVault 全盘加密的 Intel macOS 虚拟机在进入系统前会停留在固件解锁界面，此阶段的键鼠输入由引导固件直接处理。本工具基于 OpenCore 1.0.8 为已停机的虚拟机生成支持绝对坐标鼠标点击与小键盘数字输入的启动镜像，虚拟机无需修改原有的虚拟键鼠硬件配置。

## 开机解锁预览

| 点击输入法菜单 | 小键盘输入测试数字 |
| --- | --- |
| ![鼠标点开输入法菜单](screenshots/filevault-pointer.png) | ![测试数字进入密码框](screenshots/filevault-keypad.png) |

## 构建与替换

构建环境需要 Windows 上的 Python 3.11+、Clang、`lld-link` 以及便携运行时自带的 `qemu-img.exe`。请先将目标虚拟机正常关机，并在仓库根目录准备依赖源码：

```powershell
python -m pip install pyfatfs==1.1.0
git clone --depth 1 --branch 1.0.8 https://github.com/acidanthera/OpenCorePkg.git "<依赖目录>\OpenCorePkg"
git clone --depth 1 --filter=blob:none --sparse --branch edk2-stable202608 https://github.com/tianocore/edk2.git "<依赖目录>\edk2"
git -C "<依赖目录>\edk2" sparse-checkout set MdePkg/Include
```

准备 [OpenCore 1.0.8 发行压缩包](https://github.com/acidanthera/OpenCorePkg/releases/tag/1.0.8)，生成并自动校验新启动镜像：

```powershell
python scripts/filevault-input/build-image.py --image "<虚拟机目录>\opencore.qcow2" --output "<虚拟机目录>\opencore-filevault.qcow2" --qemu-img "<运行时目录>\qemu\bin\qemu-img.exe" --opencore-zip "<OpenCore压缩包路径>" --opencore-source "<依赖目录>\OpenCorePkg" --edk2 "<依赖目录>\edk2"
```

确认备份文件名未被占用后，在停机状态下替换原镜像并保留备份：

```powershell
[IO.File]::Replace("<虚拟机目录>\opencore-filevault.qcow2", "<虚拟机目录>\opencore.qcow2", "<虚拟机目录>\opencore-before-filevault.qcow2")
```

如需回退，在虚拟机停机后将备份文件改回 `opencore.qcow2`。在客户端执行「重建 OpenCore」后需重新运行本脚本。
