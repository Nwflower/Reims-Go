package app

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func (a *App) startPluginControlServer() {
	a.mu.Lock()
	if a.ctx == nil || a.pluginMgr == nil || a.controlServer != nil {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	currentManager := func() *plugin.Manager {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.pluginMgr
	}
	server, err := control.ListenWithOptions(control.PipeName(), func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		mgr := currentManager()
		if mgr == nil {
			return nil, errors.New("plugin manager is not ready")
		}
		return mgr.ChannelMessage(ctx, pluginID, channel, control.SessionFrom(ctx), message)
	}, control.Options{OnSessionEnd: func(session string, targets []control.Target) {
		mgr := currentManager()
		if mgr == nil {
			return
		}
		for _, target := range targets {
			mgr.ChannelSessionClosed(target.PluginID, target.Channel, session)
		}
	}})
	if err != nil {
		a.emitLog("plugin", "Could not open local plugin control channel: "+err.Error())
		return
	}

	a.mu.Lock()
	if a.ctx == nil || a.pluginMgr == nil || a.controlServer != nil {
		a.mu.Unlock()
		_ = server.Close()
		return
	}
	a.controlServer = server
	a.mu.Unlock()
}

func (a *App) stopPluginControlServer() {
	a.mu.Lock()
	server := a.controlServer
	a.controlServer = nil
	a.mu.Unlock()
	if server != nil {
		_ = server.Close()
	}
}
