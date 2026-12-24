package app

import (
	"context"
	"path/filepath"
	"strings"
)

// The host-side frame channels of VM network cards: the Npcap bridges this
// process serves and the plugin uplinks it attached. Nothing here depends on
// a guest; the native glue decides which VMs use which channel.

// stopPacketBridge releases the VM's host-side frame channel, whether the
// Npcap bridge or a plugin provider serves it.
func (a *App) stopPacketBridge(name string) {
	a.detachProviderNetwork(name)
	a.net.packetMu.Lock()
	defer a.net.packetMu.Unlock()
	bridge := a.net.packetBridges[name]
	delete(a.net.packetBridges, name)
	if bridge != nil {
		bridge.Close()
	}
}

func (a *App) closePacketBridges() {
	a.net.packetMu.Lock()
	defer a.net.packetMu.Unlock()
	a.net.packetBridgesStopped = true
	bridges := a.net.packetBridges
	a.net.packetBridges = nil
	for _, bridge := range bridges {
		bridge.Close()
	}
}

// 同步开放本次激活的桥接入口，返回取消并等待恢复任务的清理函数。
// 停用时先等待恢复任务退出，再在同一把锁下关闭入口并释放全部通道。
func (a *App) startPacketBridgeRestore(parent context.Context, restore func(context.Context)) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	a.net.packetMu.Lock()
	a.net.packetBridgesStopped = false
	a.net.packetMu.Unlock()
	go func() {
		defer close(done)
		restore(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func sameSocketPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return a == b
	}
	if filepath.Separator == '\\' {
		return strings.EqualFold(normalizeSocketPath(a), normalizeSocketPath(b))
	}
	return normalizeSocketPath(a) == normalizeSocketPath(b)
}

func normalizeSocketPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(p))
}
