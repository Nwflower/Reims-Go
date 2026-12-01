# 系统盘小文件 I/O 基准与采样工具

本工具套件从虚拟机内部、QEMU 块设备层与 Windows 物理磁盘层同时采集系统盘读写、刷盘与延迟数据，用于定位小文件读写瓶颈：

1. 虚拟机负载层交叉编译 macOS 基准程序，测量千个 4 KiB 小文件创建与刷盘、顺序与随机读取、三层目录遍历以及跨大文件随机读取耗时。
2. 块设备层通过本地控制套接字采样读写与刷盘增量、刷盘耗时占比、延迟分位数以及虚拟磁盘到宿主文件的写放大倍率。
3. 宿主磁盘层采样 Windows 物理磁盘的平均读写延迟、队列深度、每秒读写次数与吞吐量。

## 运行方式

在目标 macOS 虚拟机已开机且开启 SSH 端口转发的前提下运行完整三层采样：

```powershell
.\scripts\io-bench\run-bench.ps1 `
  -VmDir "<DataRoot>\data\reims-ctl\vms\<vm-name>" `
  -RuntimeDir "<DataRoot>\runtimes\<runtime-id>" `
  -SshUser "<guest-user>" `
  -SshPort 2222 `
  -CacheMode warm `
  -Iterations 5 `
  -Label baseline `
  -OutDir ".\.debug\runs\io-bench-baseline"
```

需要清空虚拟机缓存时传入 `-CacheMode guest-cold -GuestSudoPurge`（需虚拟机内配置免密执行清理命令）。自动化脚本不会请求管理员提权；如需冷宿主缓存测量，请在重启宿主机或手动清理系统备用内存列表后传入 `-CacheMode both-cold`。

也可传入空预设列表与自定义命令，测量真实开发操作（如安装依赖或查看仓库状态）在三层的耗时分布：

```powershell
.\scripts\io-bench\run-bench.ps1 `
  -VmDir "<虚拟机目录>" -SshUser "<用户名>" -OutDir ".\.debug\runs\workflow" `
  -Workloads @() -WorkflowName "git-status" -WorkflowCmd "cd ~/project && git status"
```

## 自测命令

```powershell
node scripts/test.mjs quick go ./internal/qmp ./scripts/io-bench/cmd/guest-bench ./scripts/io-bench/cmd/qmp-blockstats
```
