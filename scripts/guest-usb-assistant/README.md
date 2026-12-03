# Reims USB Assistant

The macOS guest app shows Apple mobile devices in the guest’s USB tree. It refreshes automatically and reports the local Guest Tools LaunchAgent status. Mount **REIMSTOOLS** in Reims-Go before using **Open Installer** to install or repair Guest Tools.

Connect and release the physical device from the Windows host. The in-guest inventory reads devices exposed through QEMU `usb-redir`, including the runtime work tracked by [reims-vgpu #6](https://github.com/reims-go/reims-vgpu/pull/6). The community Windows plugin uses a separate shared-folder protocol for its controls.

## Build

On macOS with Xcode 15 or later, or matching Command Line Tools, run these commands from the repository root. The app supports macOS 13 and later on Intel and Apple silicon.

```sh
mkdir -p .debug/runs/guest-usb-assistant
sh scripts/guest-usb-assistant/build.sh '.debug/runs/guest-usb-assistant/Reims USB Assistant.app'
```

Copy the resulting app to **Applications** in the macOS guest. The build uses ad hoc signing for local testing.

## Source

The USB inventory parser is adapted from [mango6i’s v1.6 assistant source, commit `903dcfed`](https://github.com/mango6i/reims-go-usb-passthrough/blob/903dcfedcd8f4f4c63cb96947c40e74fcf586a0e/scripts/build-guest-app-dmg/diagnose.sh), licensed under Apache-2.0. The probe emits device type, product ID, and USB location, and excludes device serial numbers.
