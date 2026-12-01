package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

func (a *App) ensureNpcap(ctx context.Context, c networkControlClient) error {
	if packetbridge.Available() == nil {
		return nil
	}
	states, err := a.networkStates(ctx, c, networkbridge.Report{})
	if err != nil {
		return err
	}
	if err := requireNetworkMigrationStopped(states); err != nil {
		return err
	}
	return packetbridge.EnsureInstalled(ctx, filepath.Join(a.networkMigrationRoot(), "cache"), func(message string) { a.emitLog("network", message) })
}

// InstallNpcap 供网络设置及新建向导使用，与自动准备共享相同的关机检查。
func (a *App) InstallNpcap() error {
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
