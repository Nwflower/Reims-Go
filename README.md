<p align="center">
  <strong>English</strong> · <a href="./README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://reims.dev/en">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="./.github/readme/banner-dark.svg" />
      <img src="./.github/readme/banner-light.svg" width="440" alt="Reims-Go" />
    </picture>
  </a>
</p>

<p align="center">
  <strong>Run macOS in a virtual machine on your Windows PC.</strong>
</p>

<p align="center">
  <a href="https://github.com/Nwflower/Reims-Go/releases/latest"><img src="https://img.shields.io/github/v/release/Nwflower/Reims-Go?style=flat-square&label=release&color=3b8cff&labelColor=1f2433" alt="Latest release" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-3b8cff?style=flat-square&labelColor=1f2433" alt="License Apache-2.0" /></a>
  <a href="https://discord.gg/Tj682rW5rS"><img src="https://img.shields.io/badge/Discord-Join-3b8cff?style=flat-square&logo=discord&logoColor=white&labelColor=1f2433" alt="Discord" /></a>
  <a href="https://qm.qq.com/q/TBmRJlVbSo"><img src="https://img.shields.io/badge/QQ%20Group-1136042744-3b8cff?style=flat-square&logo=qq&logoColor=white&labelColor=1f2433" alt="QQ Group 1136042744" /></a>
</p>

<p align="center">
  <a href="https://trendshift.io/repositories/385884?utm_source=trendshift-badge&amp;utm_medium=badge&amp;utm_campaign=badge-trendshift-385884" target="_blank" rel="noopener noreferrer"><img src="https://trendshift.io/api/badge/trendshift/repositories/385884/daily?language=Go" alt="Nwflower%2FReims-Go | Trendshift" width="250" height="55" /></a>
</p>

<p align="center">
  <a href="./.github/readme/macos-desktop.webp">
    <img src="./.github/readme/hero-mockup.webp" width="100%" alt="The macOS Tahoe 26 desktop running on a Windows PC through Reims-Go" />
  </a>
</p>

<p align="center">
  <a href="https://github.com/Nwflower/Reims-Go/releases/latest"><img src="https://img.shields.io/badge/Download-Windows%20x64-3b8cff?style=for-the-badge&logo=github&logoColor=white&labelColor=1f2433" alt="Download from GitHub Releases" /></a>
</p>

## Requirements

| | Requirement |
| --- | --- |
| **System** | 64-bit Windows 10 or 11, with hardware virtualization enabled in BIOS |
| **GPU** | A discrete GPU with Vulkan support |
| **Memory** | 16 GB or more |
| **Storage** | At least 150 GB free outside the system drive |

Testing so far has focused on macOS Tahoe 26. Read the [disclaimer](./docs/FAQ.md#disclaimer) before use.

## Quick start

1. [Download](https://github.com/Nwflower/Reims-Go/releases/latest) and run the exe, then follow the setup guide.
2. Click **+** and choose **Offline installer** to download macOS from Apple.
3. Start the VM and click the keyboard icon to install. At Setup Assistant, click **Exit recovery mode**.
4. Click **Install…** in the Guest Tools row and follow the prompt to share the clipboard and files.

If you have a VM from an older version, read the [migration guide](./docs/MIGRATION.md) first.

## Highlights

**GPU acceleration**: [reims-vgpu](https://github.com/steelbrain/reims-vgpu) translates macOS Metal graphics to Vulkan and runs them on your discrete GPU.

**No typing during install**: the download, boot disk and virtual disk are prepared for you. The rest takes a few clicks.

**Works with Windows**: share a clipboard and a folder, drag files into the VM, and type with your Windows input method.

## Support status

✅ Supported　🟡 Partial or unverified　❌ Not supported yet

| | Feature | Notes |
| :---: | --- | --- |
| ✅ | Sharing files and the clipboard with Windows | Drag and drop or a shared folder; requires Guest Tools |
| 🟡 | Apple Account, iCloud, App Store, iMessage | Users report it working; [new accounts may be restricted](https://github.com/Nwflower/Reims-Go/issues/397) |
| ❌ | AirDrop, iPhone Mirroring | [The VM has no Apple wireless card](https://github.com/Nwflower/Reims-Go/issues/150); use the shared folder for files |
| ❌ | Wi-Fi, Bluetooth | Internet access works, but macOS shows a wired network |
| ❌ | USB passthrough, including iPhone | Not in FyRun yet; [progress](https://github.com/Nwflower/Reims-Go/issues/31) |
| ❌ | Camera | [Progress](https://github.com/Nwflower/Reims-Go/issues/145) |
| 🟡 | Sound and microphone | Sound works; the microphone is unverified |
| 🟡 | Video playback | [Some web videos flicker](https://github.com/Nwflower/Reims-Go/issues/471); [Apple TV shows a black picture](https://github.com/Nwflower/Reims-Go/issues/393) |
| 🟡 | Apps that need Apple silicon | Use the [ARM64 macOS preview (Chinese)](./docs/arm64-preview.md) |
| 🟡 | AMD and Intel GPUs | Not yet well tested |
| 🟡 | Suspend and resume, bridged networking | Unverified |
| ❌ | Multiple displays | One virtual display for now |

## More

[FAQ](./docs/FAQ.md) · [Migrate older VMs](./docs/MIGRATION.md) · [Command line](./docs/CLI.md) · [Build from source](./docs/BUILD.md) · [Architecture](./docs/ARCHITECTURE.md) · [Plugins](https://reims.dev/en/plugins) · [Changelog](./CHANGELOG.md)

See [Privacy Policy](./PRIVACY.md) for what Reims-Go stores locally and which network services it contacts.

Report problems in [Issues](https://github.com/Nwflower/Reims-Go/issues), or chat on Discord or QQ using the links above. Community link: [LINUX DO](https://linux.do/).

## License and acknowledgements

[Apache-2.0](./LICENSE); see [NOTICE](./NOTICE.md) for third-party components. This project is not affiliated with Apple and distributes no Apple files.

Thanks to [reims-vgpu](https://github.com/steelbrain/reims-vgpu), [OpenCore](https://github.com/acidanthera/OpenCorePkg), [Lilu](https://github.com/acidanthera/Lilu), [VirtualSMC](https://github.com/acidanthera/VirtualSMC), [QEMU](https://www.qemu.org/) and [Wails](https://wails.io/).

## Star History

<a href="https://www.star-history.com/#Nwflower/Reims-Go&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Nwflower/Reims-Go&type=Date&theme=dark" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=Nwflower/Reims-Go&type=Date" />
  </picture>
</a>
