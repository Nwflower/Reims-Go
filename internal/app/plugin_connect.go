package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
)

const controlDrainTimeout = 2 * time.Second

func (a *App) startPluginControlServer() {
	a.mu.Lock()
	if a.ctx == nil || a.pluginMgr == nil || a.shell.shuttingDown || a.shell.controlServer != nil {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	server, err := control.ListenWithOptions(control.PipeName(), a.handleControlRequest, control.Options{
		OnSessionStart: a.handleControlSessionStart,
		OnSessionEnd:   a.handleControlSessionEnd,
		OnSessionClose: a.handleControlSessionClose,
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
	a.shell.controlServer = server
	a.mu.Unlock()
}

// handleControlSessionStart binds a newly accepted control connection to the
// current host generation immediately at accept time (before any request is
// read), so an idle connection opened before a plugin/data-root reload cannot
// later attach to the new generation.
func (a *App) handleControlSessionStart(session string) {
	if session == "" {
		return
	}
	a.mu.Lock()
	if a.shell.controlSessionGens == nil {
		a.shell.controlSessionGens = make(map[string]uint64)
	}
	a.shell.controlSessionGens[session] = a.shell.controlGen
	a.mu.Unlock()
}

func (a *App) handleControlRequest(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
	session := control.SessionFrom(ctx)
	a.mu.Lock()
	shuttingDown := a.shell.shuttingDown
	reloading := a.shell.pluginsReloading
	mgr := a.pluginMgr
	curGen := a.shell.controlGen
	staleSession := false
	if session != "" {
		boundGen, ok := a.shell.controlSessionGens[session]
		if !ok || boundGen != curGen {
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
	if a.shell.controlSessionGens != nil {
		boundGen, boundOK = a.shell.controlSessionGens[session]
	}
	curGen := a.shell.controlGen
	reloading := a.shell.pluginsReloading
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

func (a *App) handleControlSessionClose(session string) {
	if session == "" {
		return
	}
	a.mu.Lock()
	delete(a.shell.controlSessionGens, session)
	a.mu.Unlock()
}

func sameDataRoot(aPath, bPath string) bool {
	aClean := filepath.Clean(strings.TrimSpace(aPath))
	bClean := filepath.Clean(strings.TrimSpace(bPath))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aClean, bClean)
	}
	return aClean == bClean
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
	if appRoot != "" && ((mutating && reqRoot == "") || (reqRoot != "" && !sameDataRoot(reqRoot, appRoot))) {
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
		if err = a.StopAutoInstall(req.PluginID, req.DriverID, req.VMName); err == nil {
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
	a.shell.controlGen++
	a.mu.Unlock()
	if server != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), controlDrainTimeout)
		_ = server.Drain(drainCtx)
		cancel()
	}
	a.mu.Lock()
	clear(a.shell.controlSessionGens)
	a.mu.Unlock()
}
