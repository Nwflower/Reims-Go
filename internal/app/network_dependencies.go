package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

func (a *App) ensureNpcap(ctx context.Context, c networkControlClient, heldDirs ...string) error {
	if packetbridge.Available() == nil {
		return nil
	}
	release, _, err := lockNetworkVMs(ctx, c, heldDirs...)
	if err != nil {
		return err
	}
	defer release()
	states, err := a.networkStates(ctx, c, networkbridge.Report{})
	if err != nil {
		return err
	}
	if err := requireNetworkMigrationStopped(states); err != nil {
		return err
	}
	return packetbridge.EnsureInstalled(ctx, filepath.Join(a.networkMigrationRoot(), "cache"), func(key string) { a.emitLog("network", networkmsg.Text(a.locale(), key)) })
}

// 恢复挂起虚拟机仅重开已保存的宿主通道，不修改封存的设备参数。
func (a *App) restoreVMNetworkChannels(c *reims.Client, d reims.VMDetail) (err error) {
	defer a.localizeNetworkError(&err)
	if err := a.requireNetworkMigrationComplete(); err != nil {
		return err
	}
	if d.NetworkMode != "bridge" {
		return nil
	}
	record, err := readNetworkRecord(d.Directory)
	if err != nil {
		return err
	}
	if reims.PacketBridgePort(d.ExtraArgs) > 0 {
		if err := a.preparePacketNetwork(a.baseCtx(), c, d, record); err != nil {
			return err
		}
	} else {
		report, err := networkbridge.Inspect(a.baseCtx(), d.BridgeTap, 0)
		if err != nil {
			return err
		}
		if record.Pending || !report.Ready {
			return networkmsg.Error("suspended_bridge_unready", nil)
		}
	}
	if cfg, ok := guesttools.ReadVMConfig(d.Directory); ok && cfg.ManagementOutPort > 0 && cfg.ManagementInPort > 0 && a.guestToolsEnabled() {
		srv, _, err := a.ensureGuestToolsBridge()
		if err != nil {
			return err
		}
		if _, err := srv.EnsureManagementNetwork(cfg); err != nil {
			return err
		}
		srv.RegisterVM(validatedDriveConfig(cfg))
	}
	return nil
}

// InstallNpcap 供网络设置及新建向导使用，与自动准备共享相同的关机检查。
func (a *App) InstallNpcap() (err error) {
	defer a.localizeNetworkError(&err)
	a.networkMu.Lock()
	defer a.networkMu.Unlock()
	if err := a.requireNetworkMigrationComplete(); err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 20*time.Minute)
	defer cancel()
	return a.ensureNpcap(ctx, c)
}
