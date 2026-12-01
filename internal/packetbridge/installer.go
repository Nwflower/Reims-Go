package packetbridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

const installerURL = "https://npcap.com/dist/npcap-1.90.exe"
const installerSHA256 = "682b57e1c05ef375931975c9d6ded40888f4bfdf9f4b11571e654f962f1199b6"

var installMu sync.Mutex

// EnsureInstalled 仅从官网按需下载，不打包驱动；许可及安装选项由用户在官方向导确认。
func EnsureInstalled(ctx context.Context, cacheDir string, report func(string)) error {
	if runtime.GOOS != "windows" {
		return Available()
	}
	installMu.Lock()
	defer installMu.Unlock()
	if Available() == nil {
		return nil
	}
	if report == nil {
		report = func(string) {}
	}
	dir := filepath.Join(cacheDir, "npcap")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	report("正在从 Npcap 官网下载并校验安装程序")
	path, err := fetch.Resume(ctx, netproxy.NewClient(), installerURL, filepath.Join(dir, "npcap-1.90.exe"), 0, installerSHA256, nil)
	if err != nil {
		return fmt.Errorf("Npcap 下载失败，原网络配置保持不变：%w", err)
	}
	if err := verifyInstaller(path); err != nil {
		return fmt.Errorf("Npcap 数字签名校验失败，未运行安装程序：%w", err)
	}
	report("请完成 Npcap 官方安装向导及 UAC 授权；安装完成前保持虚拟机关机")
	if err := runInstaller(ctx, path); err != nil {
		return err
	}
	if err := Available(); err != nil {
		return fmt.Errorf("Npcap 尚未就绪，完成安装或按安装程序提示重启后重试；原网络配置保持不变")
	}
	report("Npcap 已安装，可以使用所选出口")
	return nil
}
