# ReimsOS 微宿主原生模式架构规格（v1.5）

状态：已冻结（v1.5）
适用范围：独立只读微型 Linux KVM 宿主镜像流水线、Windows <-> ReimsOS 安全双向切换编排与双运行时对接
关联决策：D1、D3、D6、D7

## 1. 产品定位与隔离红线

`ReimsOS` 微宿主原生模式面向极致性能场景，通过一次性 UEFI 引导进入精简只读 Linux KVM 宿主环境，消除 Windows 后台常驻开销。在扣减微宿主自身常驻内存（目标 300–600 MiB，待验证）与合成器/扫描输出/驱动保留显存后，将绝大部分物理内存与可用显存交付虚拟机（按 16 GiB / 32 GiB / 64 GiB 机型与显卡型号真机实测确认，当前标注为「待验证」）。

硬性隔离与合规红线如下。

- 源码与构建目录绝对隔离：`ReimsOS` 镜像构建树（`mkosi` 优先，Buildroot 备选）独立于本仓库与底层引擎源码仓库之外；镜像装配阶段仅以锁定版本与 SHA-256 校验和拉取预编译外部二进制制品，绝不向 `Reims-Go` Apache-2.0 源码树引入 GPL/AGPL 代码。
- 逐制品准确许可与分发边界：明确区分「本地个人构建联调」与「未来对外分发」；每次构建必须输出锁定版本的 SPDX 物料清单（SBOM）、逐组件版权声明、固件再分发许可核查，以及 `AGPL-3.0-only` / `GPL-2.0` / `LGPL-3.0` 制品对应的完整源码交付（CCS）机制。
- 本地联调绝不推送远端；所有涉及 UEFI NVRAM 写入、Secure Boot MOK 注册与系统重启的操作必须由用户显式确认。

## 2. 只读微型 Linux KVM 镜像与早期启动解耦

### 2.1 可信早期启动链、shim 阶段二匹配与防重放交接单

为彻底消除加密数据分区早期启动循环依赖、交接单只读/读写时序冲突及重放漏洞，`ReimsOS` 确立以下不可变启动与交接协议：

1. 早期环境解耦：不可变只读根映像（`dm-verity` 保护，其根哈希硬绑定于 MOK 签名的 UKI 内核命令行）置于独立未加密系统映像区（或 ESP 子目录）；最小可信解锁、键盘输入、DRM 显示、`cryptsetup`、`dm-verity` 校验与故障回退逻辑完整打入 MOK 签名的 UKI `initramfs`。
2. `shim` 与第二阶段加载器精确匹配：上游微软签名的 `rhboot/shim` 默认按编译期 `DEFAULT_LOADER`（通常为同目录 `grubx64.efi`）加载第二阶段引导器。构建清单必须显式锁死所选签名 `shimx64.efi`、`mmx64.efi` 与第二阶段文件名（如以 MOK 签名的 `grubx64.efi` 或对应发行版 `DEFAULT_LOADER` 名称部署受信任引导桩/UKI 链式加载器），Preflight 校验三者路径与签名链一致。
3. v1 数据卷文件系统范围：为保证稀疏虚拟磁盘支持与统一的日志洁净核验，**v1 仅开放独立 NTFS 数据分区（未加密 NTFS 或采用密码/恢复密码保护器的 BitLocker `BITLK` NTFS）**；Windows 原生不可写的 `LUKS2` 以及缺少稀疏文件支持且需独立 `VolumeFlags` 校验分支的 `exFAT`，在 v1 Preflight 阶段均显式禁用并延后至后续版本评估。
4. 防重放与严格单向消费顺序（正文与时序图完全一致）：
   - 阶段 A（只读验证）：`initramfs` 完成 `dm-verity` 根校验与（如需）`BITLK` 内存解密后，先以**只读**模式挂载目标独立数据分区，读取 `handoff.json` 的单调 `nonce`，并与独立可信已消费记录（UEFI NVRAM 非敏感变量 `ReimsOSLastConsumedNonce`）比对：若 `nonce <= ReimsOSLastConsumedNonce` 则直接判定为旧交接单重放并拒绝继续启动；
   - 阶段 B（脏卷与 S4 守卫）：在只读态完成 NTFS 卷脏位、日志文件一致性、卷 GUID 与第 5.2 节 Windows S4 洁净退出核验；任一项未通过或无法确认干净，严禁升级读写，直接安全重启回 Windows；
   - 阶段 C（受限提交与防重放落盘）：仅在阶段 A 与阶段 B 全部通过后，先把 `ReimsOSLastConsumedNonce` 更新为当前 `nonce`（若写入失败则中止启动，确保即使随后升级读写前断电也不会无限循环重放），再将独立数据分区升级为受控读写挂载并将 `handoff.json` 原子标记为 `.consumed`。

```text
不可变存储布局（逻辑示意）：
  <ESP>/EFI/ReimsOS/
    shimx64.efi                # 微软 UEFI CA 签名（BSD-2-Clause，锁定版本与 DEFAULT_LOADER）
    mmx64.efi                  # MokManager（BSD-2-Clause，与 shimx64.efi 严格同版本）
    grubx64.efi                # MOK 签名的阶段二加载器（文件名精确匹配所选 shim 的 DEFAULT_LOADER）
    reimsos-uki.efi            # MOK 签名的统一内核镜像（Kernel + 含解锁/恢复的 initramfs + verity 根哈希）
  <SystemImageStore>/          # 独立未加密只读区（受 dm-verity 保护，支持 A/B 槽位）
    reimsos-root.erofs
    reimsos-root.verity        # 根哈希硬绑定于签名 UKI
  <IndependentDataPartition>/reims-go/
    handoff.json               # Windows 侧写入的交接单（含单调 nonce 与重启意图）
    vms/...                    # 独立数据分区上的 VM 磁盘（全盘与后备链均禁止跨至系统盘）
```

### 2.2 精确组件、许可与显卡栈清单

| 层级 | 组件 | 准确许可证（以锁定制品 SPDX 为准） | 职责与技术约束 | 预估常驻（待验证） |
| --- | --- | --- | --- | --- |
| 引导信任链 | `rhboot/shim`（`shimx64.efi` + 同版 `mmx64.efi`） | `BSD-2-Clause` | 微软第三方 UEFI CA 签名引导与 MOK 密钥注册 | 引导后释放 |
| 阶段二加载器 | `GRUB`（或 `systemd-boot` 匹配桩，文件名对齐 `shim` `DEFAULT_LOADER`） | `GPL-3.0-or-later`（GRUB）或 `LGPL-2.1-or-later`（`systemd-boot`） | 经 MOK 验签并启动 `reimsos-uki.efi` | 引导后释放 |
| 内核与虚拟化 | 精简 Linux LTS 内核（KVM、`vfio`、`io_uring`、`vsock`、`ntfs3`、`dm-crypt`、`dm-verity`，强制模块签名） | `GPL-2.0-only` | KVM 硬件虚拟化、加密卷与只读根校验 | ~90–140 MiB |
| NVIDIA 显卡栈 | `NVIDIA/open-gpu-kernel-modules` + 同版本 NVIDIA GSP 固件与 NVIDIA 用户态 Vulkan/GBM 驱动 | 内核模块 `MIT / GPL-2.0`；GSP 与用户态遵循 NVIDIA 对应许可（需独立核查，不可假定与 Mesa NVK 混用） | 覆盖 RTX 20/30/40/50 系独显；内核模块必须与同版本 GSP 及用户态配套 | ~100–180 MiB |
| AMD / Intel 显卡栈 | 内核 `amdgpu` / `i915` / `xe` + Mesa Vulkan（RADV / ANV） | 内核 `GPL-2.0-only` / `MIT`；Mesa `MIT` | 覆盖 AMD 与 Intel 独显/核显，`linux-dmabuf-v1` 直接扫描输出 | ~60–120 MiB |
| 硬件固件 | 裁剪版 `linux-firmware` | 各厂商可再分发固件许可（逐项登记于 SBOM） | Wi-Fi、蓝牙与 GPU 固件按需加载 | ~20–40 MiB |
| 显示与音频 | `cage`（Wayland kiosk）+ PipeWire + WirePlumber | `MIT` | 单全屏窗口直接扫描输出与低延迟音频 | ~40–80 MiB |
| 存储与系统 | `systemd` 极简 PID 1 + `cryptsetup`（含 `BITLK`） | `LGPL-2.1-or-later` / `GPL-2.0-or-later` | 最小化 init、加密卷解锁与干净卸载 | ~30–60 MiB |
| Reims 监督代理 | `reims-native-agent`（Linux 版，产自本仓） | `Apache-2.0` | 统一全屏遮罩、退出热键菜单与状态机 | ~10–25 MiB |
| Reims 虚拟化引擎 | `reims-vmm`（外部预编译 KVM 制品） | `AGPL-3.0-only` | 主链路 KVM 虚拟机监控器（锁定版本 + SHA-256 + 对应源码指引） | ~20–60 MiB |
| Reims 图形后端 | `reims-vgpu`（外部预编译图形库制品） | `GPL-2.0-or-later OR LGPL-3.0-or-later` | 虚拟 GPU 加速库（锁定版本 + SHA-256 + 对应源码指引） | ~20–50 MiB |
| 可选兼容运行时 | 便携 Linux QEMU-KVM（仅选装旧 macOS 兼容包时拉取） | `GPL-2.0-only`（附对应源码指引） | 外部独立制品挂载，不耦合进基础镜像 | 按需启动 |

显存可用口径：在 `ReimsOS` 下同样存在 `cage` 合成器、DRM 扫描输出缓冲与显卡驱动内部保留显存，实际可交付显存以真机按 GPU 型号与 `VK_EXT_memory_budget` 采样值为准（待验证）。

## 3. 安全双向切换编排（UEFI `BootNext` 事务与回滚协议）

遵循 UEFI 2.10 第 3 章规范，Windows 侧切换编排实施以下硬门禁与防冲突协议：

1. 默认返回路径硬门禁：Preflight 读取 `BootOrder` 与 `BootCurrent`，必须确认有效的 Windows Boot Manager 为当前 `BootOrder` 默认返回路径；**若无法确认默认返回路径指向 Windows，一律拒绝自动发起 `BootNext` 切换**（不作降级放行）。
2. `Boot####` 每次进入前核验与重建：UEFI 规范允许固件清理未出现在 `BootOrder` 中的孤立启动项；因此每次进入前均核对 `ReimsOS` `Boot####` 项的设备路径与 `shimx64.efi` 路径指纹，缺失时自动重建，始终不改写 `BootOrder`；卸载功能同步清理本程序创建的 `Boot####` 项。
3. 写入前复核与第三方 `BootNext` 拒绝覆盖：在预检与实际写入 `BootNext` 前均重新读取现有 `BootNext`（最大限度收窄 TOCTOU 窗口）；一旦存在非本程序排队的第三方 `BootNext`，立即中止切换并提示用户先完成既有重启。
4. 写后读回校验与身份核对回滚：写入 `BootNext` 后立即读回验证完全等于本次目标 `Boot####`；若随后的干净重启被用户取消、被策略拦截或调用失败，回滚前必须**再次读取 `BootNext` 并核对其仍等于本会话写入的 `Boot####`** 后才执行删除（若已被外部改写则禁止误删），同时清理未消费的 `handoff.json`。
5. 诚实断电与人工恢复指引：若在写入 `BootNext` 后、固件消费前发生断电，下次开机将消费一次 `BootNext`；若遭遇损坏 UKI 或固件拒启，恢复指引明确说明通过主板一次性启动菜单（F8/F11/F12）手工选择 Windows Boot Manager 回到 Windows。

```mermaid
sequenceDiagram
    participant User as 用户
    participant Go as Reims-Go (Windows)
    participant UEFI as UEFI NVRAM
    participant OS as ReimsOS (UKI + initramfs)
    participant VM as reims-vmm (KVM) / QEMU

    User->>Go: 请求以 ReimsOS 模式启动 VM
    Go->>Go: 硬门禁（UEFI / Windows 默认 BootOrder / 分区 GUID 与 backing chain / 卷类型 / S4 / BitLocker 提示）
    Go->>User: 展示确认卡（含重启、Secure Boot 与 BitLocker 风险说明）
    User->>Go: 显式确认重启
    Go->>Go: 写入带单调 nonce 与重启意图的 handoff.json
    Go->>UEFI: 核验/重建 Boot#### -> 写入前复查 BootNext 无冲突 -> 写入并读回校验
    Go->>Go: 发起干净重启（取消或失败时复查 BootNext 身份后回滚）
    UEFI->>OS: 删除 BootNext -> shimx64.efi -> grubx64.efi -> reimsos-uki.efi
    OS->>OS: 校验 BootCurrent 匹配 ReimsOS 项 + dm-verity 只读根；按需解锁 BITLK
    OS->>OS: 只读挂载 NTFS 数据分区 -> 核验 nonce > ReimsOSLastConsumedNonce 与独立 S4/脏卷守卫
    OS->>UEFI: 写入 ReimsOSLastConsumedNonce = nonce（防重放提交）
    OS->>OS: 升级数据分区读写并原子标记 handoff.json 已消费
    OS->>User: 显示全屏软件渲染遮罩与阶段进度
    OS->>VM: 启动 KVM 客体并等待首帧门控
    OS->>User: 撤除遮罩进入客体全屏
    User->>OS: 按退出热键（默认 Ctrl+Shift+F）
    OS->>User: 弹出三按钮全屏卡片（退出 / 挂起 / 取消）
    User->>OS: 选择退出或挂起
    OS->>VM: 优雅关机或经指纹与空间校验的持久快照
    OS->>OS: sync -> umount -> cryptsetup close
    OS->>UEFI: reboot（按已验证的默认 BootOrder 回到 Windows）
```

## 4. Secure Boot、MOK 与 BitLocker 风险边界

- 第三方 UEFI CA 信任核查：部分 OEM 设备、Secured-Core PC 或企业策略默认未信任 Microsoft 第三方 UEFI CA，部署前必须探测固件 `db` / `dbx` 与 Secure Boot 状态，不满足时提前中止并提示原因。
- MOK 注册与撤销闭环：`shimx64.efi` 与 `mmx64.efi` 严格同版本配套；所有内核模块按同信任链签名以兼容内核 lockdown；提供完整的 MOK 注册失败回退与 `mokutil` 撤销指引。
- BitLocker 恢复密钥风险提示：修改 UEFI 启动项或注册 MOK 可能改变 TPM PCR 测量值并触发 Windows BitLocker 恢复屏，首次配置前必须强制提示用户备份恢复密钥并显式确认。

## 5. NTFS、Windows S4 休眠与加密卷全链路守卫

### 5.1 全磁盘与后备链（Backing Chain）分区守卫

- Windows 侧 Preflight 按物理磁盘 GPT 分区 GUID / 卷唯一标识（Volume GUID）递归校验目标 VM 的全部磁盘、差分子盘与后备链，明确拒绝位于 Windows 系统盘上的 VHDX/镜像文件绕过。
- 任意关联存储位于 `%SystemDrive%` 所在卷时阻止切换并引导迁移。

### 5.2 三类证据分离与 S4 洁净态独立核验（含加密系统盘硬拒挂）

UEFI `BootNext` 与 `BootCurrent` 仅保存 16 位启动项编号（且 `BootNext` 在移交控制前已被固件删除），不能用于与 `nonce` 绑定或证明 Windows 已洁净退出；Windows 重启前写入的 `handoff.json` 同样只代表重启意图，无法独立对抗「写后断电」。因此严格区分三类独立证据：

1. 启动项身份核验：核对 `BootCurrent` 对应本程序注册的 `ReimsOS` `Boot####` 项（仅确认当前加载项身份，不凭此区分固件 `BootNext` 与手工引导同一 `Boot####` 项；是否有效交接由下方防重放与未消费交接单独立裁决）。
2. 交接单防重放证据：在只读态核对 `handoff.json` 的卷 GUID 与 `nonce > ReimsOSLastConsumedNonce`，并在验证全部通过后先提交 `ReimsOSLastConsumedNonce` 再升级读写。
3. 独立 S4 非休眠与脏卷证据：
   - Windows 系统盘未加密可只读探查时：Linux 侧必须同时独立验证 a) Windows 系统盘不存在有效休眠状态的 `hiberfil.sys`；b) 目标独立数据分区 NTFS 卷头无脏位且 `$LogFile` 处于完全洁净态。
   - 当 Windows 系统盘已加密（如启用 BitLocker）导致 Linux 无法独立验证系统盘非休眠状态时，因无法从独立可信介质证明 Windows 未进入 S4 混合休眠/快速启动，v1 一律拒绝读写挂载该 NTFS 数据分区（绝不凭 Windows 事前签发的意图单放行，也绝不使用 `force` 强制挂载），展示明确中文/英文原因并安全重启回 Windows。

### 5.3 `cryptsetup BITLK` 保护器范围与失败路径

- v1 仅支持密码或恢复密码保护器（与第 2.1 节范围严格一致）；Preflight 在 Windows 侧探测目标数据卷 BitLocker 保护器类型，若为仅 TPM 自动解锁、外部密钥文件或无密码/恢复密码可用，提前告知用户补充密码/恢复密码保护器或改用非加密独立 NTFS 数据分区。
- 解锁界面支持有限次重试与随时取消（取消后安全重启回 Windows）；严禁明文保存密码或恢复密钥至 ESP 或 `handoff.json`。

## 6. ReimsOS 内的双运行时对接与跨系统挂起兼容矩阵

`ReimsOS` 内部复用与 Windows 原生模式一致的 `reims-native-agent` 状态机与交互协议：

| 能力项 | `reims-vmm`（Linux KVM `run`，待验证） | 便携 Linux QEMU-KVM（可选兼容包，待验证） |
| --- | --- | --- |
| 启动、最低协议与制品指纹 | `reims-vmm run` + `--control unix:<path>`（Control Plane `>= 1`，启动前按版本 + SHA-256 制品指纹与 probe 探测参数；缺失恢复能力时一律拒绝加载已挂起实例） | 便携 Linux QEMU + QMP Unix Socket（启动前核验版本 + SHA-256 制品指纹与 `CapSuspend` 能力；缺失恢复能力时一律拒绝加载已挂起实例） |
| 显示与首帧 | `cage` + `linux-dmabuf-v1` + 带 `window_gen` 的 `display.first_frame` | `cage` + Wayland 窗口 + QMP 启发式门控 |
| 退出热键 | `vmm-host` Linux 窗口 / `reims-vgpu-window` 上报 `input.hotkey` | 合成器/窗口辅助通道上报 |
| 跨系统持久挂起兼容矩阵与未知态排他 | 必须全部匹配六项指纹方可允许恢复：1) 客体架构与 CPU/设备模型；2) 固件版本与 NVRAM 指纹；3) 完整磁盘与后备链清单及哈希/代次；4) GPU 虚拟地址快照格式版本；5) 两端运行时与 `reims-vgpu` 兼容版本；6) 目标存储空间预检通过。写盘采用临时文件 + `fsync` + 原子提交。若保存或恢复中断进入 `state_indeterminate`（参考 `internal/qmp/migrate.go`，此时原 VM 进程可能仍在运行），**在允许用户丢弃快照或冷启动之前，必须先核验原 VM 进程已彻底退出、磁盘与会话排他锁已释放且运行态确认为已停止** | 同上遵循六项指纹核验、原子提交以及 `state_indeterminate` 进程/锁排他性前置核验后再允许丢弃或冷启动 |
| 优雅关机 | 复用分离后的原子单次 ACPI 与锁内代次强停 | 复用 QMP `system_powerdown` 与用户确认强停 |

## 7. 验收与故障注入矩阵

所有实机指标在物理机端到端验证完成前均标记为「待验证」。

| 验收维度 / 故障注入场景 | 必须满足的验收门槛 | 验证状态 |
| --- | --- | --- |
| 微宿主空闲常驻 RAM | 按 16/32/64 GiB 宿主实测记录，目标 300–600 MiB | 待验证 |
| 客体可用物理 RAM 与 VRAM | 扣除微宿主与合成器/驱动保留量后实测记录可用比例 | 待验证 |
| 已有第三方 `BootNext` 或 Windows 非默认 `BootOrder` | Preflight 拒绝覆盖或拒绝切换，不改写第三方启动计划 | 待验证 |
| 写入 `BootNext` 后取消重启或重启调用失败 | 复核 `BootNext` 身份后仅撤销本会话写入项与未消费交接单 | 待验证 |
| 孤立 `Boot####` 被固件清理后再次进入 | Preflight 自动重建匹配的 `Boot####` 且不改写 `BootOrder` | 待验证 |
| 损坏 UKI / Secure Boot MOK 拒绝 | 启动器安全中止，恢复文档提供主板启动菜单手工回 Windows 指引 | 待验证 |
| 加密数据分区（`BITLK` NTFS）启动与防重放 | 早期可信环境正常弹出解锁屏，无循环依赖；旧 `nonce` 被 `ReimsOSLastConsumedNonce` 拒绝；`LUKS2` 与 `exFAT` 在 v1 预检明确禁用 | 待验证 |
| 写入 `handoff.json` 后重启前断电 / BIOS 手工引导 / 旧交接单残留 | 缺乏有效未消费交接单或存在脏卷/休眠态时拒绝读写挂载，安全回 Windows | 待验证 |
| 系统盘上的 VHDX 或后备链跨越至系统盘 | Windows 侧按卷 GUID 递归识别并阻止切换 | 待验证 |
| 数据分区脏 NTFS 或系统盘加密导致无法独立验证 S4 | `ReimsOS` 一律拒绝 `rw` 挂载且不使用 `force`，安全重启回 Windows，0 数据损坏 | 待验证 |
| 跨系统挂起保存/恢复中断（`state_indeterminate`） | 先核验原 VM 进程退出与磁盘锁释放，再允许用户显式丢弃或冷启动，禁止静默复用 | 待验证 |
| 客体运行中断电 / 写入 `BootNext` 后消费前断电 | 分别验证两次断电窗口的真实启动表现与 0 数据损坏 | 待验证 |
