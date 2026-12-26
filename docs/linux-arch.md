# Run Reims-Go on Arch Linux

This guide is for any Arch Linux x86_64 machine, including Arch derivatives that use the same official package names. Linux ARM64 is not a supported host.

The Linux client is built from this repository. There is no published Linux desktop package yet. A portable Linux runtime is also unpublished, so `runtime fetch` currently stops with `Linux runtime not published`. Install a trusted local `linux-x86_64` runtime archive before starting a VM. The system QEMU package is not a substitute.

One Arch x86_64 KVM host has built the client, started an Intel macOS guest, and used NAT. Other CPUs, GPUs, and Arch installs remain unverified.

## What the machine needs

- Arch Linux x86_64
- CPU virtualization enabled in firmware (Intel VT-x or AMD SVM)
- `/dev/kvm` present and readable by your user
- A Vulkan driver for the GPU that will accelerate the guest
- Enough free space for the data folder, runtime, installer, and virtual disk on a writable mount

## Install packages

Build tools and the desktop client:

```sh
sudo pacman -S --needed base-devel gcc pkgconf go nodejs pnpm gtk3 webkit2gtk-4.1 libsecret
```

The Linux build uses Go, pnpm, and WebKitGTK directly and does not require the Wails CLI. Use Go 1.27.5 or newer, Node.js 22 or newer, and pnpm 10 or newer.

Libraries the portable QEMU runtime loads from the host:

```sh
sudo pacman -S --needed gtk3 glib2 libepoxy pixman libpng gnutls libusb libseccomp alsa-lib libpulse libpipewire libjpeg-turbo opus vulkan-icd-loader mesa libdrm zstd systemd-libs
```

`spice`, `libslirp`, and `dtc` ship inside the portable runtime. Do not install the distribution QEMU stack to replace that runtime.

Install the Vulkan driver that matches your GPU:

```sh
# Intel
sudo pacman -S --needed vulkan-intel
# AMD
sudo pacman -S --needed vulkan-radeon
# NVIDIA proprietary driver
sudo pacman -S --needed nvidia-utils
```

A desktop Secret Service such as `gnome-keyring` or `kwallet` stores plugin secrets when the session bus provides one. If Secret Service is absent on first setup, the client stores a local fallback key in the user config directory.

## Allow KVM

Confirm firmware virtualization and the device node:

```sh
lscpu | grep -i virtualization
ls -l /dev/kvm
```

If `/dev/kvm` is missing, load the vendor module and check again:

```sh
sudo modprobe kvm_intel   # Intel
sudo modprobe kvm_amd     # AMD
```

If `/dev/kvm` exists but your user cannot open it:

```sh
sudo usermod -aG kvm "$USER"
```

Log out and back in, then run `id` to confirm `kvm` is listed. `doctor` reports permission denied until that new session.

## Build and start the client

From the repository root:

```sh
node scripts/build-linux.mjs
.debug/runs/linux-client/reims-go doctor
.debug/runs/linux-client/reims-go
```

## Install a local Linux runtime

Until a Linux runtime release is published, import a trusted local `linux-x86_64` archive into the user data directory from Setup / Host View or via CLI:

```sh
.debug/runs/linux-client/reims-go runtime install /path/to/reims-runtime-linux-x64-<commit>.tar.zst
```

## Notes and current limits

- Guest networking uses QEMU user-mode NAT (macOS recognizes the adapter as Ethernet). Per-VM physical uplink bridging remains Windows-only.
- Client updates on Linux stay manual.
- Auto-install OCR on Linux is not yet included; unattended installation remains unverified.
