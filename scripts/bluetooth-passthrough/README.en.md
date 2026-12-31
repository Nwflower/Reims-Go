# Connect a Magic Trackpad to macOS in a Reims-Go VM

[中文说明](README.md)

This project lets you pass a USB Bluetooth adapter through to a Reims-Go VM and pair a Magic Trackpad directly in macOS.

## What worked?

| Device | Tested setup |
| --- | --- |
| USB Bluetooth adapter | CSR8510 A10 (`0A12:0001`, `REV_8891`) |
| Trackpad | Apple Magic Trackpad 2 |
| System | Windows 11 23H2 + macOS Sequoia 15 (Intel) |

One adapter was tested successfully. Check **Device Manager → adapter properties → Details → Hardware IDs** for `USB\VID_0A12&PID_0001&REV_8891`. Revisions can vary even under the same name. Other models have yet to be tested.

## 1. Check the adapter

Shut down the VM. If you have multiple identical Bluetooth adapters, plug in just one. On Windows, run [Zadig](https://zadig.akeo.ie/) as administrator and choose **Options → List All Devices**. Select the adapter with USB ID **0A12 0001** and install WinUSB. Skip installation if WinUSB already appears on the left. Selecting a mouse or keyboard by mistake can disable it.

Use Python 3.11 or 3.12. Open PowerShell in the repository root, adjust the first four lines and use the same window for all steps.

```powershell
$root = 'D:\Data\reims-go'
$vm = Join-Path $root 'data\reims-ctl\vms\macos-sequoia'
$bin = Join-Path $root 'runtimes\c3f4008\qemu\bin'
$zip = 'D:\Downloads'
python scripts/bluetooth-passthrough/check-device.py --qemu "$bin\qemu-system-x86_64.exe"
```

Continue when the check prints the USB argument for step 3.

## 2. Build a boot image

Download the three RELEASE ZIPs to `$zip`. Keep their original names and leave them zipped.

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

Check that the command prints the new path ending in `opencore-csr.qcow2`.

## 3. Enable passthrough

With the VM still off, back up the original and switch to the new image.

```powershell
$backup = "$vm\opencore-before-csr.qcow2"
if (Test-Path $backup) { throw 'Backup exists' }
[IO.File]::Replace("$vm\opencore-csr.qcow2", "$vm\opencore.qcow2", $backup)
```

In VM Settings → Advanced → Extra QEMU arguments, append the following once, leaving a space after any existing arguments. Save and start the VM.

```text
-device usb-host,id=csrbt,bus=xhci.0,vendorid=0x0a12,productid=0x0001
```

## 4. Pair the trackpad

Disconnect the trackpad from Windows. In macOS, open System Settings → Bluetooth and turn it on. Switch the trackpad off for five seconds, then back on. Choose it under Nearby Devices and click Connect.

## Troubleshooting

- **Device check failed** — Check the hardware ID, WinUSB and adapter count. QEMU needs `usb-host` and the VM log should show `qemu-xhci,id=xhci`.
- **Bluetooth turns itself off** — Check the active boot image. Rebuilding OpenCore in the app can replace the patched copy.
- **Other devices appear** — Check whether Windows reconnected to the trackpad and repeat step 4.

<details>
<summary>Versions and diagnostic commands</summary>

In macOS Terminal, check the USB device, loaded drivers, NVRAM and controller address.

```sh
ioreg -p IOUSB | grep -i CSR
kmutil showloaded | grep -i -e Lilu -e BlueToolFixup
nvram -p | grep -i bluetooth
system_profiler SPBluetoothDataType
```

Tested on Reims-Go v0.2.17-dev-4bc20ec, runtime c3f4008, QEMU 11.1.90 and firmware v8891 c8891. The installer was 15.8.3 (24H241). The exact build at pairing time is unverified.

The builder checks the ZIPs, adds Lilu 1.7.2 and BlueToolFixup 2.7.2 for Darwin 24.x, then runs ocvalidate and qemu-img. It expects a standalone 128 MiB Reims OpenCore 1.0.8 x64 image with its EFI partition at 1 MiB.

The address stayed NULL with the drivers alone. OpenCore now resets `bluetoothExternalDongleFailed` to one zero byte and `bluetoothInternalControllerInfo` to 14 zero bytes via NVRAM Delete/Add at boot. In this test the address became valid and state changed to On. [Reported LE pairing issue on the same revision](https://github.com/acidanthera/bugtracker/issues/2561)

</details>

<details>
<summary>Restore the original setup</summary>

Shut down, remove the arguments added in step 3 and check that `$vm` points to the right VM.

```powershell
$backup = "$vm\opencore-before-csr.qcow2"
$failed = "$vm\opencore-csr-disabled.qcow2"
if (Test-Path $failed) { throw 'Choose a fresh backup name' }
[IO.File]::Replace($backup, "$vm\opencore.qcow2", $failed)
```

EFI variables can persist. To use the adapter in Windows again, restore its previous driver in Device Manager. Keep boot images private.

</details>
