# 迁移旧版 QEMU 虚拟机

[English](./MIGRATION.md)

Windows x64 上的 x86-64 macOS 虚拟机现在由 FyRun 引擎运行。旧版创建的虚拟机需要迁移一次。

迁移前，请先在旧版中恢复已挂起的虚拟机并正常关机，然后备份虚拟机目录。

## 在界面中迁移

点「启动」时，应用会检查虚拟机，需要迁移时弹出引导。

## 用命令行迁移

```powershell
reims-go vm migrate --check macos-tahoe | Out-Host     # 只检查，不修改文件
reims-go vm migrate macos-tahoe | Out-Host             # 迁移
reims-go vm migrate --rollback macos-tahoe | Out-Host  # 还原 OpenCore
```

以下操作需要明确加上参数才会执行：

| 参数 | 作用 |
| --- | --- |
| `--upgrade-nvme` | 把已装好系统的 SATA 磁盘控制器切换为 NVMe |
| `--discard-legacy-suspend` | 丢弃旧版挂起状态，未保存的工作会丢失 |

## 回滚范围

迁移前的 OpenCore 镜像保存在虚拟机目录的 `opencore.pre-fyrun.qcow2`。`--rollback` **只还原 OpenCore 镜像**，不会还原磁盘控制器设置，也不会恢复已丢弃的挂起状态，所以仍需提前备份。

遇到自定义 EFI 或旧版挂起状态时，迁移默认中止，不会直接覆盖。
