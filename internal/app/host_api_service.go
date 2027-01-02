package app

import (
	"sync"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

// HostAPIService owns the state and RPC handlers for all host-side plugin
// capabilities: computer-use VM control & held inputs, secret materialization,
// host downloads, plugin elevation prompts, and panel file grants.
// Keeping this state off *App isolates lock domains and keeps *App focused on
// Wails IPC bindings and desktop lifecycle coordination.
type HostAPIService struct {
	app       *App
	traceRoot *vmuse.Root // guarded by App.mu

	// Plugin panel file grants (plugin_bridge_files.go).
	filesMu     sync.Mutex
	pluginFiles map[string]pluginFileGrant

	// Computer-use VM ownership, held console inputs, and fallback manager.
	ownedMu               sync.Mutex
	computerUseOwnedVMs   map[string]map[string]bool
	computerUseCloneMu    sync.Mutex
	heldMu                sync.Mutex
	computerUseHeld       map[string]map[string]*heldInputs
	fallbackComputerUseMu sync.Mutex
	fallbackComputerUse   *console.Manager

	// Materialized secret tracking lock (secret_materialize_flow.go).
	materializedMu sync.Mutex

	// Active host-managed plugin downloads (download_host_flow.go).
	pluginDownloads pluginDownloadStore

	// Plugin elevation requests (elevate_flow.go).
	elevatePromptMu sync.Mutex
	elevateMu       sync.Mutex
	elevatePending  map[string]chan bool
	elevateSeq      uint64
	elevateEmit     func(ElevationPrompt)
	elevateDismiss  func(string)
	elevateRunner   elevationRunner
}

func (h *HostAPIService) fallbackComputerUseMgr(a *App) *console.Manager {
	h.fallbackComputerUseMu.Lock()
	defer h.fallbackComputerUseMu.Unlock()
	if h.fallbackComputerUse == nil {
		h.fallbackComputerUse = builtin.NewComputerUseManager(a.runtimeConfig).WithFyRun(fyRunConsole)
	}
	return h.fallbackComputerUse
}

func (h *HostAPIService) closeFallbackComputerUse() {
	h.fallbackComputerUseMu.Lock()
	mgr := h.fallbackComputerUse
	h.fallbackComputerUseMu.Unlock()
	if mgr != nil {
		mgr.Close()
	}
}

func (h *HostAPIService) ResetPluginFiles() {
	h.filesMu.Lock()
	h.pluginFiles = make(map[string]pluginFileGrant)
	h.filesMu.Unlock()
}

func (a *App) hostAPISvc() *HostAPIService {
	a.mu.Lock()
	if a.hostAPI.app == nil {
		a.hostAPI.app = a
	}
	svc := &a.hostAPI
	a.mu.Unlock()
	return svc
}
