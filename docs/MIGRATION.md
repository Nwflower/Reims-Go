# Migrating older QEMU VMs

[简体中文](./MIGRATION.zh-CN.md)

On Windows x64, x86-64 macOS VMs now run on the FyRun engine. VMs created by older versions need to be migrated once.

Before migrating, resume any suspended VM in the older version and shut it down normally. Then back up the VM folder.

## In the app

When you click **Start**, the app checks the VM and opens a guide if it needs migration.

## From the command line

```powershell
reims-go vm migrate --check macos-tahoe | Out-Host     # Check only; changes nothing
reims-go vm migrate macos-tahoe | Out-Host             # Migrate
reims-go vm migrate --rollback macos-tahoe | Out-Host  # Restore OpenCore
```

These actions only happen when you pass the option:

| Option | Effect |
| --- | --- |
| `--upgrade-nvme` | Switches the disk controller of an installed system from SATA to NVMe |
| `--discard-legacy-suspend` | Discards the older suspend state; unsaved work is lost |

## What rollback restores

The original OpenCore image is kept as `opencore.pre-fyrun.qcow2` in the VM folder. `--rollback` **restores only the OpenCore image**. It does not revert the disk controller or bring back a discarded suspend state, so you still need a backup.

Migration stops by default if it finds a custom EFI or an older suspend state. It does not overwrite them.
