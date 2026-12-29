# macOS portable runtime boundary

## Native paths

The desktop, CLI and VM creation paths use the Go installer client. It reads Apple's software update catalog and distribution plists, negotiates Internet Recovery, verifies signed recovery chunklists and checks the package against the HTTPS integrity manifest. It writes a GPT disk containing HFS+ `Installer/InstallAssistant.pkg` and FAT32 `RECOVERY/com.apple.recovery.boot`. Both transfers target reserved file extents. The built-in HTTP provider handles a missing or failed downloader. Completed media is checked before publication. Existing incompatible partial images require explicit removal.

New and upgraded installations share one portable registry and one installer directory. The default paths remain `config/reims-ctl/vms.toml` and `data/reims-ctl/installers` under the selected data root. Explicit runtime directory overrides still apply. The client preserves the existing lock, filenames and resume markers. Deletion checks registered paths including custom VM directories. There is no second inventory to synchronize. The pinned OpenCore and OVMF cache keeps its legacy names so runtime builds with matching pins can reuse it.

The registry reader handles idle Q35 inventory with recognized configuration and regular disk and OpenCore files. Standard logs are read directly under the registered VM directory, up to the latest 4 MiB. OpenCore language and SMBIOS changes continue to use the Go FAT32/plist helpers. Standalone installer operations no longer launch either helper or require a selected QEMU runtime.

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
