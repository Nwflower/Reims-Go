# macOS portable runtime boundary

## Native paths

The desktop, CLI and VM creation paths use the Go installer client. It reads Apple's software update catalog and distribution plists, negotiates Internet Recovery, verifies signed recovery chunklists and checks the package against the HTTPS integrity manifest. It writes a GPT disk containing HFS+ `Installer/InstallAssistant.pkg` and FAT32 `RECOVERY/com.apple.recovery.boot`. Both transfers target reserved file extents. The built-in HTTP provider handles a missing or failed downloader. Completed media is checked before publication. Existing incompatible partial images require explicit removal.

New and upgraded installations share one portable registry and one installer directory. The default paths remain `config/reims-ctl/vms.toml` and `data/reims-ctl/installers` under the selected data root. Explicit runtime directory overrides still apply. The client preserves the existing lock, filenames and resume markers. Deletion checks registered paths including custom VM directories. There is no second inventory to synchronize. The pinned OpenCore and OVMF cache keeps its legacy names so runtime builds with matching pins can reuse it.

The registry reader handles idle Q35 inventory with recognized configuration and regular disk and OpenCore files. Standard logs are read directly under the registered VM directory, up to the latest 4 MiB. OpenCore language and SMBIOS changes continue to use the Go FAT32/plist helpers. Standalone installer operations no longer launch either helper or require a selected QEMU runtime.

## Experimental FyRun boot test on Windows x64

Use a stopped, installed Q35 x86-64 guest in the default VM directory. Both
the NVMe system disk and OpenCore must be standalone QCOW2 files in that
directory. The test does not start QEMU or invoke reims-ctl or qemu-img.

```powershell
reims-go vm fyrun-probe --gpu-dll D:\runtime\reims_vgpu_c.dll --gpu-rom D:\runtime\ReimsGraphics.rom --out .debug\runs\tahoe-test --seconds 120 macos-tahoe
```

Use a new output directory under an existing parent. Supply trusted local
graphics files. The DLL executes in the FyRun process. The command resolves
the installed `fyrun` runtime unless you supply `--fyrun-exe <absolute-path>`.
It checks the required options and WHP before booting. FyRun must support
`--nvme-opencore`. The system and OpenCore disks use separate NVMe
controllers at PCI slots 0x0a and 0x0b. Missing capabilities stop the test
without falling back to QEMU.

The probe reads CPU and RAM settings from the VM. Pass `--cpus 1` to isolate
secondary processor startup for one run. It uses a single 1280×720
display and xHCI input, and omits networking, host shares and QEMU extra
arguments. SMC services are provided by OpenCore VirtualSMC inside the guest
image (zero host Apple SMC emulation and zero OSK provisioning).
It holds the source media read-only and discards temporary disks
and private firmware variables after the child exits. `--verbose-boot` adds
XNU diagnostics to a disposable OpenCore copy. The normal startup path and
the saved configuration remain unchanged for new and existing installations.

On Windows 10 build 19045 (8 vCPUs, 8 GiB RAM, RTX 4070 Ti), FyRun booted
the isolated Tahoe copy past FileVault unlock and `HANDOFF TO XNU` into
the rendered macOS 26 desktop with Metal-to-Vulkan presentation (`reims-vgpu`),
native Win32 windowing (`--window`), NAT networking (`--net-mode nat` with SSH
port forwarding), USB UAC2 audio (`--usb-uac`), Windows named-pipe RPC control,
offline `fyrun img snapshot` management, and verified interactive pointer focus,
Apple menu activation, and USB keyboard input (Spotlight `Cmd+Space` and text
typing without Keyboard Setup Assistant after aligning FyRun's USB HID vendor
ID to `0x0627`).

### FyRun macOS cutover foundation

`internal/macos/fyrun` encapsulates VirtualSMC launch orchestration
(`Manager`, `LaunchOptions`), reboot supervision (`Supervisor` handling exit
code `10` with rapid-restart protection), and native `fyrun img` disk and
snapshot wrappers (`ImgClient`) in preparation for the one-shot FyRun macOS
cutover. There is no transitional per-VM dual-engine toggle; `builtin.driver.reims-macos`
continues using the existing QEMU path until the full cutover completes.
End-to-end cutover against the default user data directory remains 待验证.

This is a headless test. A trusted local controller can attach via
`--control-stdio` using FyRun JSON lines v1. Without a controller, an encrypted
guest may stay at the unlock screen. Never put a password on the command line.
Inspect `serial.log`, `fyrun.log` and `frame.png` locally before sharing them.
A successful command means a frame was captured. Even `HANDOFF TO XNU`
only confirms the bootloader handoff. Verify desktop interaction separately.

## Legacy runtime calls

The installed QEMU runtime still owns its live VM state and upstream configuration. Its manifest still requires the control executable. The following compatibility paths remain.

| Location | Operations and dependency |
| --- | --- |
| `internal/macos/reims/reims.go` | `list` for unknown, incomplete, empty or potentially running inventories, `show` for effective settings and QMP details, and `logs` for alternative runtime layouts. |
| `reims.go`, `cow_guard.go`, `cow_provision.go`, `physical_disk.go` | `create`, `set`, `insert`, `eject`, `delete`, `start`, `stop` and `update-opencore` use runtime-owned migrations, validation, boot assembly, device configuration, process supervision and registration. Creation with resolved media passes an explicit installer path. |
| `relocation.go` | A disposable registry isolates the copied VM while the runtime applies `set` and `insert`. Direct host edits to upstream-managed `vm.toml` are forbidden by the architecture test. |
| `network.go`, `usb.go` | `command` supplies the actual launch topology. `usb` handles platform enumeration, selection and hotplug. |
| Help probes and `incoming_windows.go` | Detect capture, headless, USB and incoming options and validate live restore receipts for the selected build. |
| `internal/runtime` | Child environment and executable metadata are preserved for those runtimes. A bundled controller may itself invoke its matching utility for firmware and OpenCore assembly. |

Removing these calls requires a runtime that exports equivalent capabilities or a new owner for VM configuration, migration, boot assembly and supervision. No fallback changes existing user settings. Live Apple service compatibility, guest boot, custom runtime versions and hardware remain 待验证.
