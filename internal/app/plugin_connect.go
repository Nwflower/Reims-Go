package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
)

const controlDrainTimeout = 2 * time.Second

// bumpControlGenLocked advances the host control generation and atomically
// synchronizes the live control.Server under App.mu -> Server.mu.
// Caller must hold App.mu.
func (a *App) bumpControlGenLocked() {
	a.controlGen++
	if a.shell.controlServer != nil {
		a.shell.controlServer.SetGeneration(a.controlGen)
	}
}

func (a *App) startPluginControlServer() {
	a.mu.Lock()
	if a.ctx == nil || a.pluginMgr == nil || a.shell.shuttingDown || a.shell.controlServer != nil {
		a.mu.Unlock()
		return
	}
	initialGen := a.controlGen
	a.mu.Unlock()

	server, err := control.ListenWithOptions(control.PipeName(), a.handleControlRequest, control.Options{
		InitialGeneration: initialGen,
		CheckRoot: func(root string, gen uint64) error {
			a.mu.Lock()
			if a.cfg == nil || a.shell.shuttingDown || a.shell.reloadDone != nil || gen != a.controlGen {
				a.mu.Unlock()
				return control.ErrHostNotReady
			}
			current := a.cfg.DataRoot
			a.mu.Unlock()
			if !dataroot.SamePath(root, current) {
				return control.ErrDataRootMismatch
			}
			return nil
		},
		OnSessionEnd: a.handleControlSessionEnd,
	})
	if err != nil {
		a.emitLog("plugin", "Could not open local plugin control channel: "+err.Error())
		return
	}

	a.mu.Lock()
	if a.ctx == nil || a.pluginMgr == nil || a.shell.shuttingDown || a.shell.controlServer != nil {
		a.mu.Unlock()
		_ = server.Close()
		return
	}
	// Sync server generation to current controlGen in case a reload happened
	// while ListenWithOptions was opening the named pipe.
	server.SetGeneration(a.controlGen)
	a.shell.controlServer = server
	a.mu.Unlock()
}

func (a *App) handleControlRequest(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
	session := control.SessionFrom(ctx)
	sessionGen, hasSessionGen := control.SessionGenFrom(ctx)
	a.mu.Lock()
	shuttingDown := a.shell.shuttingDown
	reloading := a.shell.reloadDone != nil
	generation := a.pluginGeneration
	mgr, curGen := generation.pluginMgr, generation.controlGen
	staleSession := false
	if hasSessionGen {
		staleSession = sessionGen != curGen
	} else if session != "" {
		if a.shell.controlServer != nil {
			boundGen, ok := a.shell.controlServer.SessionGeneration(session)
			staleSession = !ok || boundGen != curGen
		} else {
			staleSession = true
		}
	}
	a.mu.Unlock()

	if shuttingDown {
		return nil, control.ErrHostShuttingDown
	}
	if reloading || staleSession {
		return nil, control.ErrHostNotReady
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(generation.context(), cancel)
	defer stop()
	defer cancel()
	if pluginID == control.HostPluginID && channel == control.ChannelAutoInstall {
		return a.handleControlAutoInstall(ctx, message)
	}
	if mgr == nil {
		return nil, control.ErrHostNotReady
	}
	return mgr.ChannelMessage(ctx, pluginID, channel, session, message)
}

func (a *App) handleControlSessionEnd(session string, targets []control.Target) {
	a.mu.Lock()
	var (
		boundGen uint64
		boundOK  bool
	)
	if a.shell.controlServer != nil {
		boundGen, boundOK = a.shell.controlServer.SessionGeneration(session)
	}
	curGen := a.controlGen
	reloading := a.shell.reloadDone != nil
	shuttingDown := a.shell.shuttingDown
	mgr := a.pluginMgr
	a.mu.Unlock()

	// Never deliver an old plugin generation's OnSessionEnd to a newly created
	// plugin manager after reload, nor during shutdown.
	if !boundOK || boundGen != curGen || reloading || shuttingDown || mgr == nil {
		return
	}
	for _, target := range targets {
		if target.PluginID == control.HostPluginID {
			continue
		}
		mgr.ChannelSessionClosed(target.PluginID, target.Channel, session)
	}
}

func (a *App) handleControlAutoInstall(ctx context.Context, message json.RawMessage) (json.RawMessage, error) {
	var req control.AutoInstallRequest
	if err := json.Unmarshal(message, &req); err != nil {
		return nil, fmt.Errorf("invalid auto-install control request: %w", err)
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	a.mu.Lock()
	appRoot := ""
	if a.cfg != nil {
		appRoot = a.cfg.DataRoot
	}
	a.mu.Unlock()
	reqRoot := strings.TrimSpace(req.DataRoot)
	mutating := action == "resume" || action == "stop"
	if appRoot != "" && ((mutating && reqRoot == "") || (reqRoot != "" && !dataroot.SamePath(reqRoot, appRoot))) {
		return nil, errors.New("data_root_mismatch: running desktop app uses a different data directory")
	}
	var (
		res any
		err error
	)
	switch action {
	case "status":
		if strings.TrimSpace(req.VMName) == "" {
			res, err = a.listAutoInstallStatuses(req.PluginID)
		} else {
			res, err = a.GetAutoInstallStatus(req.PluginID, req.DriverID, req.VMName)
		}
	case "resume":
		if strings.TrimSpace(req.VMName) == "" {
			return nil, errors.New("vm name is required for auto-install resume")
		}
		res, err = a.resumeAutoInstallFromControl(ctx, req.PluginID, req.DriverID, req.VMName)
	case "stop":
		if strings.TrimSpace(req.VMName) == "" {
			return nil, errors.New("vm name is required for auto-install stop")
		}
		if err = a.stopAutoInstallFromControl(ctx, req.PluginID, req.DriverID, req.VMName); err == nil {
			res = map[string]any{"ok": true}
		}
	case "diagnostic":
		if strings.TrimSpace(req.VMName) == "" {
			return nil, errors.New("vm name is required for auto-install diagnostic")
		}
		res, err = a.GetAutoInstallDiagnosticSummary(req.PluginID, req.DriverID, req.VMName)
	default:
		return nil, fmt.Errorf("unknown auto-install control action %q", req.Action)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func (a *App) stopPluginControlServer() {
	a.mu.Lock()
	server := a.shell.controlServer
	a.shell.controlServer = nil
	a.controlGen++
	if server != nil {
		server.SetGeneration(a.controlGen)
	}
	a.mu.Unlock()
	if server != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), controlDrainTimeout)
		_ = server.Drain(drainCtx)
		cancel()
	}
}
