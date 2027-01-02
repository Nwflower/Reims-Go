# Build from source

[简体中文](./BUILD.zh-CN.md)

## Windows x64

Install Go 1.27.5+, Node.js 22, pnpm 10, and the [Wails CLI](https://wails.io/docs/gettingstarted/installation) v2.17.1, then run `wails build` in the repository root. The binary is written to `build\bin\reims-go.exe`.

## Apple silicon macOS (experimental)

The macOS client uses the standalone Nivfold runner (`Virtualization.framework`) instead of the Windows runtime. Build Nivfold first with `sh build.sh` (requires Xcode with Swift 6; runs on macOS 13+), then build the client:

```sh
node scripts/build-macos.mjs --runtime ../nivfold/.debug/runs/nivfold/nivfold
.debug/runs/macos-client/reims-go doctor
.debug/runs/macos-client/reims-go
```

Omit `--runtime` to rebuild the client only (verified for ARM64 architecture, version, and local code signature without removing an existing runner). Mac plugin secrets use AES-256-GCM under a per-user Keychain key (`keychain:v1:`), while Windows retains DPAPI (`dpapi:v1:`). You can create ARM64 VMs from an Apple `.ipsw` restore image via the UI or CLI:

```sh
client=.debug/runs/macos-client/reims-go
"$client" vm create --ipsw /absolute/path/to/Restore.ipsw mac-test
"$client" vm start mac-test
```

The Apple silicon backend cannot open Windows x86-64 VMs and does not yet support snapshots, suspend, restore points, shared folders, or Reims vGPU.

## Arch Linux x86_64 (experimental)

Follow [`linux-arch.md`](./linux-arch.md) to install official packages, enable KVM, and build without Wails CLI:

```sh
node scripts/build-linux.mjs
.debug/runs/linux-client/reims-go doctor
.debug/runs/linux-client/reims-go
```

Online `runtime fetch` does not yet publish a Linux archive, so import a trusted local `linux-x86_64` archive before starting a VM.

## Tests

Run `node scripts/test.mjs ci` for frontend, Go, Darwin filesystem, and simulated driver suites. Set `REIMS_TEST_KEYCHAIN=1` on macOS to exercise Keychain round-trips, or run `node scripts/test.mjs applevz .debug/runs/macos-client/nivfold` to validate a built runner.

### x86 macOS release checklist

- [ ] Package Q35 with the local reims-go/reims-vgpu repository and the full clean DLL build commit (`-VGpuRepo` and `-VGpuCommit`). Verify the x86 graphics subset and source notices in `share/x86`.
- [ ] On an installed macOS desktop, check Metal support with `system_profiler SPDisplaysDataType` for new and migrated VMs. Animate or scroll a window and verify host GPU command buffers, then restart and repeat. Recovery alone cannot verify Metal.
