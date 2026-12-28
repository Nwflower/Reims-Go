# 插件启动权限与实验性硬件契约

## 启动参数

`vm:intent` 允许插件声明回环端口转发。下例在本机 2222 端口接收 TCP 连接，转到客体 22 端口。两个端口的取值范围都是 1 至 65535。可选的 `protocol` 接受 `tcp` 和 `udp`，默认使用 TCP。`hostAddress` 只能省略或填写 `127.0.0.1`。

```json
{
  "permissions": ["vm:intent"],
  "contributes": {
    "portForwards": [{"hostPort": 2222, "guestPort": 22}]
  }
}
```

Sidecar 可以在 `hook/vm.beforeStart` 的结果中直接返回同样的 `portForwards` 数组。使用参数账本的 QEMU 驱动会为每条规则生成一对用户态网络后端和 virtio 网卡。客体需要支持该网卡。Apple VZ 会提示不支持的启动变更。

原始参数需要高风险权限 `vm:raw-args`。L1 的 `ruleHooks` 仍需声明 `vm:intent`，其中 `append_args` 的 `tokens` 自动列入审核清单。Sidecar 须预先在 `contributes.rawLaunchArgs` 声明可选参数组，启动时在 `args[].tokens` 中逐组原样返回。仅声明参数组不会自动应用。

```json
{
  "permissions": ["vm:intent", "vm:raw-args"],
  "contributes": {
    "rawLaunchArgs": [["-rtc", "base=utc"], ["-no-reboot"]],
    "hooks": [{"event": "vm.beforeStart", "blocking": true, "onFailure": "ignore"}]
  }
}
```

审核界面显示完整参数组。宿主对有序的分组令牌 JSON 计算 SHA-256，参数增删、改值和重排都会让原授权失效。首次安装与已有插件升级都需要确认原始参数，旧版只声明 `vm:intent` 的原始参数规则须更新清单。宿主保留用户已有的启停选择，不会通过升级自动授权。扫描和启动都会检查值域，禁止命令执行、主机路径共享及身份覆盖等参数。

只有声明 `blocking: true` 且持有 `vm:intent` 的启动前钩子可以通过 `block_reason` 否决启动。调用错误和超时默认记录警告并继续。阻塞钩子可设置 `onFailure: "block"` 让这些故障也阻止启动。生命周期事件按已批准的 `fs:vm_dir` 和 `qmp:write` 分别提供目录与 QMP 地址。Sidecar 的默认熔断条件是十分钟内三次崩溃或启动失败。

## Windows 进程隔离

清单顶层设置 `"sandbox": "appcontainer"` 可让独立的单文件 Sidecar 使用临时 AppContainer 配置。宿主只提供可读可执行的程序副本及标准流，使用零网络能力，握手省略 `dataDir` 和 `appDataRoot`，并通过 `sandbox` 返回隔离模式。已批准的宿主接口仍可用。程序不能依赖同目录 DLL、持久工作目录或直接连接 localhost。其他系统或隔离初始化失败时拒绝启动。未声明隔离的现有和新装插件仍以完整用户权限运行，权限清单仅约束宿主接口。隔离模式改变后会重新审核。

## ReimsVMM contracts-v1.3

以下声明仅用于校验与检查报告。宿主尚未向 VMM 下发配置或启动 RDBP 工作进程，握手不会发布对应稳定能力。`inputFilters` 也标记为实验性。

```json
{
  "permissions": ["device:audio-output"],
  "contributes": {
    "hardwareProfiles": [{
      "schema": 1,
      "id": "community.hybrid",
      "vcpu_affinity": "performance-preferred",
      "io_affinity": "auto",
      "host_simd_cap": "avx2",
      "jit_code_cache_mib": 256,
      "tlb_entries_per_vcpu": 4096,
      "audio_period_frames": 256,
      "gpu_quirks": ["vk.prefer_dedicated_transfer"]
    }],
    "deviceBackends": [{
      "kind": "audio-output",
      "abiMajor": 1,
      "features": 1,
      "sandbox": "appcontainer"
    }]
  }
}
```

`hardwareProfiles` 使用严格的 TuningProfile 字段与数值范围，单项最大 64 KiB。设备后端要单独声明 `device:<kind>`，不会因此获得 `driver:vm`。当前清单仅接受 AppContainer 后端。后续 RDBP 握手须将 `abiMajor` 映射到 `abi_major`，使用包含 PRIVATE_SHM_COPY 位的无符号 64 位特性掩码，并在运行时协商队列、共享区与工作进程信息。
