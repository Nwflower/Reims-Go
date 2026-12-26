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

var installMu sync.Mutex

// EnsureInstalled 仅从官网按需下载，不打包驱动；许可及安装选项由用户在官方向导确认。
// onDone 若非空，保证在本次安装流程完全结束后（包含后台续跑结束或提前返回）恰好调用一次。
func EnsureInstalled(ctx context.Context, cacheDir string, checkIdle func(context.Context) error, report func(string), onDone func()) error {
	if runtime.GOOS != "windows" {
		if onDone != nil {
			onDone()
		}
		return Available()
	}
	return waitForInstall(ctx, func(installCtx context.Context) error {
		return ensureInstalled(installCtx, cacheDir, checkIdle, report)
	}, onDone)
}

func waitForInstall(ctx context.Context, install func(context.Context) error, onDone func()) error {
	if err := ctx.Err(); err != nil {
		if onDone != nil {
			onDone()
		}
		return err
	}
	// 任务一旦提交，取消只结束调用方等待，排队、下载和安装仍需继续，且锁等资源需待后台结束后再释放。
	result := make(chan error, 1)
	go func() {
		var err error
		func() {
			if onDone != nil {
				defer onDone()
			}
			err = install(context.WithoutCancel(ctx))
		}()
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return networkmsg.Error("npcap_install_pending", ctx.Err())
	}
}

func ensureInstalled(ctx context.Context, cacheDir string, checkIdle func(context.Context) error, report func(string)) error {
	installMu.Lock()
	defer installMu.Unlock()
	release, err := AcquireNpcapInstall()
	if err != nil {
		return err
	}
	defer release()
	if Available() == nil {
		return nil
	}
	// 获得系统启动保护后重新核对，关闭首次检查与安装开始之间的竞争窗口。
	if checkIdle != nil {
		if err := checkIdle(ctx); err != nil {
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
	path, err := fetch.Resume(ctx, netproxy.NewClient(), installerURL, filepath.Join(dir, "npcap-1.90.exe"), 0, installerSHA256, nil)
	if err != nil {
		return networkmsg.Error("npcap_download", err)
	}
	if err := verifyInstaller(path); err != nil {
		return networkmsg.Error("npcap_signature", err)
	}
	report("network.log.npcap_wizard")
	if err := runInstaller(ctx, path); err != nil {
		return err
	}
	if err := Available(); err != nil {
		return networkmsg.Error("npcap_unready", nil)
	}
	report("network.log.npcap_ready")
	return nil
}
