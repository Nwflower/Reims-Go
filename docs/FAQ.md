# FAQ

[简体中文](./FAQ.zh-CN.md)

## Is it legal to run macOS on a non-Apple PC?

The macOS license only permits virtualization on Apple hardware, so check whether your use complies. Reims-Go distributes no Apple files; your PC downloads the installer directly from Apple.

## Windows SmartScreen blocked the exe. What now?

The app is not code-signed yet. Check the file against `SHA256SUMS.txt` on the Releases page first, then click **More info** → **Run anyway**.

## Does it need admin rights or collect data?

Everyday use needs no admin rights. Windows asks for approval when you turn on system features such as virtualization, or install Npcap.

The app collects no usage statistics. It connects to Apple, GitHub and the plugin market. If you turn on GitHub acceleration or encrypted DNS, or download other system images, it also connects to those services.

## What if the app won't start properly?

Run `reims-go --safe-mode` to start without plugins. If that doesn't help, open an [issue](https://github.com/Nwflower/Reims-Go/issues) with the output of `reims-go doctor`.

## How do I uninstall it?

Quit from the system tray, then delete `reims-go.exe`, the data folder you chose, and `%APPDATA%\reims-go`. **The data folder contains your VMs and cannot be recovered once deleted.** Windows virtualization stays on if you enabled it.

## Disclaimer

- This project is provided "as is", without warranty of any kind, express or implied, including merchantability, fitness for a particular purpose and non-infringement.
- Changing virtualization settings, modifying virtual disks and migrating VMs all carry risk. Back up first.
- This project is not affiliated with or endorsed by Apple, Microsoft or the reims-vgpu project. macOS is a trademark of Apple Inc.
- This repository contains and distributes no Apple binaries, macOS system files or OSK keys. You are responsible for complying with Apple's software license agreement.
