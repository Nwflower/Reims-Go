package packetbridge

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/internal/networkmsg"
)

const installerURL = "https://npcap.com/dist/npcap-1.90.exe"
const installerSHA256 = "682b57e1c05ef375931975c9d6ded40888f4bfdf9f4b11571e654f962f1199b6"

var (
	installMu           sync.Mutex
	acquireInstallGuard = AcquireNpcapInstall
	checkAvailable      = Available
	downloadInstaller   = func(ctx context.Context, dst string) (string, error) {
		return fetch.Resume(ctx, netproxy.NewClient(), installerURL, dst, 0, installerSHA256, nil)
	}
	verifyInstallerFile = verifyInstaller
	execInstaller       = runInstaller
)

// EnsureInstalled 仅从官网按需下载，不打包驱动；许可及安装选项由用户在官方向导确认。
func EnsureInstalled(ctx context.Context, cacheDir string, checkIdle func() error, report func(string)) error {
	if runtime.GOOS != "windows" {
		return checkAvailable()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bgCtx := context.WithoutCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- ensureInstalled(bgCtx, cacheDir, checkIdle, report) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		// 只取消调用方等待；后台仍持有系统互斥量，直到真实安装进程退出。
		return networkmsg.Error("npcap_install_pending", ctx.Err())
	}
}

func ensureInstalled(ctx context.Context, cacheDir string, checkIdle func() error, report func(string)) error {
	installMu.Lock()
	defer installMu.Unlock()
	release, err := acquireInstallGuard()
	if err != nil {
		return err
	}
	defer release()
	if checkAvailable() == nil {
		return nil
	}
	// 获得系统启动保护后重新核对，关闭首次检查与安装开始之间的竞争窗口。
	if checkIdle != nil {
		if err := checkIdle(); err != nil {
			return err
		}
	}
	if report == nil {
		report = func(string) {}
	}
	dir := filepath.Join(cacheDir, "npcap")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	report("network.log.npcap_download")
	path, err := downloadInstaller(ctx, filepath.Join(dir, "npcap-1.90.exe"))
	if err != nil {
		return networkmsg.Error("npcap_download", err)
	}
	if err := verifyInstallerFile(path); err != nil {
		return networkmsg.Error("npcap_signature", err)
	}
	report("network.log.npcap_wizard")
	if err := execInstaller(ctx, path); err != nil {
		return err
	}
	if err := checkAvailable(); err != nil {
		return networkmsg.Error("npcap_unready", nil)
	}
	report("network.log.npcap_ready")
	return nil
}
