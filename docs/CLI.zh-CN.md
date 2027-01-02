# 命令行

[English](./CLI.md)

在 PowerShell 中运行：

```powershell
reims-go doctor | Out-Host                    # 检查电脑环境与运行时
reims-go runtime fetch | Out-Host             # 安装或更新运行时
reims-go installer download tahoe | Out-Host  # 从 Apple 下载安装包
reims-go vm create macos-tahoe | Out-Host     # 新建虚拟机
reims-go vm start macos-tahoe | Out-Host      # 启动虚拟机
```

`reims-go` 是桌面程序，加上 `| Out-Host`（在 `cmd` 里用 `| more`）可以让终端等待输出完成。

运行 `reims-go help` 查看全部子命令。插件导致启动异常时，用 `reims-go --safe-mode` 跳过插件。
