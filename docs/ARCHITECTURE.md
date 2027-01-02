# Architecture and specifications

[简体中文](./ARCHITECTURE.zh-CN.md)

## Components

```text
Reims-Go Desktop / CLI (Go + Wails + Plugin Host)
├─▶ Installer & Boot Pipeline
│    ├─▶ Direct Apple catalog download (offline installer / recovery)
│    └─▶ Pure-Go OpenCore ESP builder (pinned Lilu + VirtualSMC, zero Apple files)
└─▶ FyRun Runtime (Rust WHPX Q35 VMM, JSON-lines control RPC)
     ├─▶ OVMF UEFI → OpenCore → macOS XNU (x86-64)
     ├─▶ NVMe (system / OpenCore / installer / Guest Tools) + xHCI + USB UAC
     ├─▶ VirtIO-Net (built-in user-mode NAT / DHCP / DNS or Npcap L2 bridge)
     ├─▶ ReimsGraphics PCI → reims_vgpu_c (Metal → Vulkan) → Host GPU
     └─▶ Guest Tools (10.0.2.2 gateway: clipboard, WebDAV share, drag-and-drop, IME)
```

See [macos-runtime-boundary.md](./macos-runtime-boundary.md) for the runtime boundary, [plugin-launch.md](./plugin-launch.md) for the plugin launch contract, and the [decision index](./adr/README.md) for design decisions.

## Specifications

| Item | Capability |
| --- | --- |
| **Guest OS** | macOS Tahoe 26 (x86-64 on Windows x64). ARM64 guests are a [preview](./arm64-preview.md) on Windows x64 and experimental on Apple silicon Macs |
| **Virtualization** | FyRun (Rust WHPX Q35 VMM) on Windows x64; Nivfold (`Virtualization.framework`) on Apple silicon macOS; KVM experimental build on Arch Linux x86_64 |
| **Graphics** | [reims-vgpu](https://github.com/steelbrain/reims-vgpu) Metal-to-Vulkan translation on your host GPU (NVIDIA RTX verified; no software fallback under FyRun) |
| **Display** | Automatic HiDPI resolution recommendation up to 5K (`5120×2880` / `5120×3200`), borderless fullscreen, window aspect-ratio lock |
| **Bootloader** | Native pure-Go OpenCore ESP builder with pinned `Lilu` and `VirtualSMC` (zero Apple OSK literals) |
| **Storage** | Multi-controller NVMe (`disk`, OpenCore, installer, Guest Tools), QCOW2 / RAW, CoW clones, restore points, resize and compact |
| **Networking** | Built-in user-mode NAT (DHCP, active-adapter Windows DNS, loopback TCP/SSH port forwarding) and optional Npcap L2 bridge |
| **Audio & Input** | USB UAC audio, xHCI keyboard and absolute tablet pointer, host Windows IME text forwarding |
| **Host Interop** | Guest Tools bidirectional clipboard, WebDAV shared folder (`ReimsShare`), drag-and-drop transfer, SSH and VS Code Remote-SSH |
| **Control & Plugins** | Wails desktop GUI, system tray, full CLI ([`CLI.md`](./CLI.md)), and plugin system ([`pkg/pluginproto`](../pkg/pluginproto)) |
