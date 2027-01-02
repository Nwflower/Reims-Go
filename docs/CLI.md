# Command line

[简体中文](./CLI.zh-CN.md)

Run these in PowerShell:

```powershell
reims-go doctor | Out-Host                    # Check the PC and runtime
reims-go runtime fetch | Out-Host             # Install or update the runtime
reims-go installer download tahoe | Out-Host  # Download an installer from Apple
reims-go vm create macos-tahoe | Out-Host     # Create a VM
reims-go vm start macos-tahoe | Out-Host      # Start the VM
```

`reims-go` is a desktop program. Adding `| Out-Host` (or `| more` in `cmd`) makes the terminal wait for its output.

Run `reims-go help` for every subcommand. If a plugin prevents the app from starting properly, run `reims-go --safe-mode` to skip plugins.
