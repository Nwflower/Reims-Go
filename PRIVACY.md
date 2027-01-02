# Privacy Policy

[简体中文](./PRIVACY.zh-CN.md)

Applies to: Reims-Go (version: v0.3.2-alpha.5 and later)
Last updated: 2027-01-02

Reims-Go is a local desktop app, and your virtual machines and settings stay on your PC. It has no user accounts, no telemetry or usage analytics, and no automatic crash-report uploads. It checks GitHub automatically for app updates, and connects to other services only when you download files or turn on optional features. Optional plugins come from third parties, who are responsible for their own data practices.

## What Is Saved Locally

Reims-Go saves a small pointer file (`location.json` in `%APPDATA%\reims-go` on Windows, or your system user config folder on Linux/macOS) to remember your chosen data folder.

All other app data lives in the data folder you choose: settings, virtual machines, disks, snapshots, screen thumbnails, downloaded installers and runtimes, caches, and logs. Secret plugin settings are stored encrypted using your operating system's protection rather than plain text. On Windows, the app window also stores UI preferences and cache in the system WebView2 user data folder for the executable.

Exporting a troubleshooting package creates a local zip file in your data folder's `reports` folder and does not upload it. Common paths, hardware IDs, and tokens are redacted, though logs may still contain unexpected text—review the archive before sharing it.

## When It Connects to the Internet

| Purpose | Connects to | Trigger |
| --- | --- | --- |
| App update checks | GitHub | Automatic (at startup and every 6 hours) |
| App, runtime, and boot files | GitHub, Arch Linux mirrors | Triggered by you |
| macOS installers and restore images | Apple | Triggered by you |
| Plugin market and packages | GitHub, jsDelivr CDN, package links | Triggered by you |
| Linux images and bridged networking | Official Linux mirrors, Npcap | Triggered by you |
| GitHub mirror and Host DNS proxy | Your chosen mirror or DNS service | Only when enabled by you |

Requests include your IP address and a generic app name (plus your GitHub token if set in your environment when querying GitHub's API), and follow your proxy settings except Apple Internet Recovery, which connects directly. Enabling Host DNS proxy for a VM may send guest DNS queries to your chosen or default third-party DNS service. The FyRun runtime makes no background network requests of its own—only guest traffic and port forwards you configure.

## What Virtual Machines Can Access on Your PC

Sharing stays local to your PC and follows your settings:

- Clipboard and drag-and-drop work only when Guest Tools is enabled, and can be adjusted or turned off anytime.
- Shared folders and drives expose only locations you explicitly add.
- Keyboard, mouse, and input-method text go to the VM while its window is focused. Turning on sound may also let the VM use your default microphone. Hardware passthrough such as USB or camera depends on runtime support and your explicit selection.
- Guest Tools can sync your system timezone (configurable in settings). Local SSH forwarding (and optional `~/.ssh/config` entries) runs when you use it, and AI or automation access is off by default unless you enable it per VM.

## Third-Party Plugins

Plugins are optional extensions installed by you, with permissions and risks shown before enabling. Unsandboxed native plugins have the same permissions as your current OS user account, and theme scripts run inside the app window. Third-party plugins are maintained by their own authors, who are responsible for how they handle data and network traffic.

## How to Delete Data

You can turn off sharing, Host DNS, mirror acceleration, automation access, or plugins in Settings, and clear saved plugin secrets there. Deleting a VM (without keeping files) removes its folder and logs; cached thumbnails, `~/.ssh/config` entries, and per-VM plugin settings can be removed manually.

Reims-Go is distributed as a portable executable (including via WinGet). Removing or uninstalling it leaves behind your data folder, `%APPDATA%\reims-go\location.json`, the WebView2 user data folder for the executable, OS-stored plugin secret keys, `~/.ssh/config` entries you added, and optional system changes you approved separately (such as Windows virtualization, Npcap, Defender exclusions, or compatibility registry settings). Quit from the tray and remove those items manually to erase local data.

## Changes and Contact

Updates are published in this repository and recorded in its commit history and release notes. For privacy questions or reports, open an issue at https://github.com/Nwflower/Reims-Go/issues. This document summarizes how the codebase works and is not legal advice.
