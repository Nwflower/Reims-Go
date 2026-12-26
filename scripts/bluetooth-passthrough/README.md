#  Reims-Go 虚拟机中下MACOS连接 Magic Trackpad

[English](README.en.md)

本项目将 USB 蓝牙适配器直通给 Reims-Go 虚拟机，可在 macOS 里直接配对 Magic Trackpad 触控板。

## 哪些设备试过？

下面这套组合已成功配对。

| 设备 | 实测型号或版本 |
| --- | --- |
| USB 蓝牙适配器 | CSR8510 A10（`0A12:0001`，`REV_8891`） |
| 触控板 | Apple Magic Trackpad 2  |
| 系统 | Windows 11 23H2 + macOS Sequoia 15（Intel） |

**同名适配器也可能有不同版本。** 在 Windows 设备管理器里，右键蓝牙适配器 → 属性 → 详细信息 → 硬件 ID。找这一行：

```text
USB\VID_0A12&PID_0001&REV_8891
```

只实测了手上有的适配器。其他型号待验证。

## 第一步　检查蓝牙适配器

虚拟机关机。如果有多只相同的蓝牙适配器，只插一个。

在windows上以管理员模式打开 [Zadig](https://zadig.akeo.ie/)，点 **Options → List All Devices**。选中 USB ID 为 **0A12 0001** 的适配器，安装 WinUSB。左侧已经显示 WinUSB 就跳过。别选到鼠标或键盘，换错驱动会影响使用。

安装 Python 3.11 或 3.12，在项目根目录打开 PowerShell。把前四行改成自己的数据目录、虚拟机名、运行时目录和下载目录。后面的命令都在同一个窗口运行。

```powershell
$root = 'D:\Data\reims-go'
$vm = Join-Path $root 'data\reims-ctl\vms\macos-sequoia'
$bin = Join-Path $root 'runtimes\c3f4008\qemu\bin'
$zip = 'D:\Downloads'
python scripts/bluetooth-passthrough/check-device.py --qemu "$bin\qemu-system-x86_64.exe"
```

看到 `-device usb-host` 开头的参数后，先记下来，第三步会用到。如果脚本报错，先看文末的排查说明。

## 第二步　生成启动盘副本

下载下面三个版本的 **RELEASE.zip**，放到上面的 `$zip` 目录，保留原文件名，不用解压。

[OpenCore 1.0.8](https://github.com/acidanthera/OpenCorePkg/releases/tag/1.0.8) · [Lilu 1.7.2](https://github.com/acidanthera/Lilu/releases/tag/1.7.2) · [BrcmPatchRAM 2.7.2](https://github.com/acidanthera/BrcmPatchRAM/releases/tag/2.7.2)

```powershell
python -m pip install pyfatfs==1.1.0
python scripts/bluetooth-passthrough/build-image.py `
  --image "$vm\opencore.qcow2" `
  --output "$vm\opencore-csr.qcow2" `
  --qemu-img "$bin\qemu-img.exe" `
  --opencore-zip "$zip\OpenCore-1.0.8-RELEASE.zip" `
  --lilu-zip "$zip\Lilu-1.7.2-RELEASE.zip" `
  --brcm-zip "$zip\BrcmPatchRAM-2.7.2-RELEASE.zip"
```

看到输出路径以 `opencore-csr.qcow2` 结尾，说明副本已生成。若提示文件已存在，先检查之前生成的副本，别覆盖原备份。

## 第三步　启用蓝牙直通

确认虚拟机仍处于关机状态。运行下面的命令，备份原启动盘并换上新副本。

```powershell
$backup = "$vm\opencore-before-csr.qcow2"
if (Test-Path $backup) { throw 'Backup exists' }
[IO.File]::Replace("$vm\opencore-csr.qcow2", "$vm\opencore.qcow2", $backup)
```

打开 Reims-Go → 虚拟机设置 → 高级 → 额外 QEMU 参数。保留原有内容，在末尾加一个空格，再粘贴下面这一行。已有相同参数就跳过。

```text
-device usb-host,id=csrbt,bus=xhci.0,vendorid=0x0a12,productid=0x0001
```

保存设置，启动虚拟机。

## 第四步　配对触控板

1. 如果触控板还连着 Windows，先断开连接。
2. 在 macOS 打开「系统设置 → 蓝牙」，打开蓝牙开关。
3. 把触控板关掉，等 5 秒再打开。在「附近设备」中找到自己的触控板，点「连接」。

## 遇到问题？

- **检测没通过**　检查硬件 ID、WinUSB 和适配器数量。运行时需要支持 `usb-host`，虚拟机的 `logs/qemu.log` 里应有 `qemu-xhci,id=xhci`。
- **蓝牙开关自动关闭**　确认启动盘已替换。若在客户端重建过 OpenCore，需要重新制作副本。
- **能搜到其他设备，搜不到触控板**　检查 Windows 是否自动连回了触控板，再试一次第四步。

<details>
<summary>查看驱动、版本和排查命令</summary>

在 macOS 终端运行以下命令，依次检查 CSR 设备、两个驱动、蓝牙启动设置和控制器状态。

```sh
ioreg -p IOUSB | grep -i CSR
kmutil showloaded | grep -i -e Lilu -e BlueToolFixup
nvram -p | grep -i bluetooth
system_profiler SPBluetoothDataType
```

本次在 Reims-Go v0.2.17-dev-4bc20ec、运行时 c3f4008、QEMU 11.1.90 上测试。适配器报告固件 v8891 c8891。安装镜像为 15.8.3 (24H241)，配对时的系统构建号待验证。

脚本适用于 128 MiB 的独立 Reims OpenCore 1.0.8 x64 启动盘，EFI 分区偏移 1 MiB。它会校验三个压缩包，加入 Lilu 1.7.2 和 BlueToolFixup 2.7.2（Darwin 24.x），再用 ocvalidate 和 qemu-img 检查副本。

本次只加载驱动时蓝牙地址显示 NULL。通过 OpenCore 的 NVRAM Delete/Add 在每次启动时将 `bluetoothExternalDongleFailed` 设为 1 个零字节、`bluetoothInternalControllerInfo` 设为 14 个零字节后，控制器出现有效地址，状态为 On。[同修订号的低功耗蓝牙配对问题记录](https://github.com/acidanthera/bugtracker/issues/2561)

</details>

<details>
<summary>如何恢复原来的设置？</summary>

正常关机，删掉第三步追加的参数。确认 `$vm` 指向目标虚拟机，再运行：

```powershell
$backup = "$vm\opencore-before-csr.qcow2"
$failed = "$vm\opencore-csr-disabled.qcow2"
if (Test-Path $failed) { throw 'Choose a fresh backup name' }
[IO.File]::Replace($backup, "$vm\opencore.qcow2", $failed)
```

恢复后，已写入的 EFI 变量可能仍会保留。要把适配器交回 Windows，可在设备管理器中回退到原来的蓝牙驱动。启动盘含本机信息，请将备份留在本地。

</details>
