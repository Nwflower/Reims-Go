package app

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/service/guestlink"
)

type SharedFolderInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	HostPath  string `json:"host_path"`
	Writable  bool   `json:"writable"`
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Issue     string `json:"issue,omitempty"`
}

type SharedFolderSettings struct {
	RequiredAgentVersion int                `json:"required_agent_version"`
	Folders              []SharedFolderInfo `json:"folders"`
}

var folderSlugSeparators = regexp.MustCompile(`[^a-z0-9_-]+`)

func newSharedFolderID(name string) string {
	slug := strings.Trim(folderSlugSeparators.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	if slug == "" {
		return "folder-" + strings.ToLower(rand.Text()[:8])
	}
	slug = strings.TrimRight(slug[:min(len(slug), 40)], "-_")
	return slug + "-" + strings.ToLower(rand.Text()[:6])
}

func (a *App) folderPolicy() guestlink.FolderPathPolicy {
	return guestlink.FolderPolicyForRoot(a.currentDataRoot())
}

func (a *App) directoryVolume(path string) (host.DirectoryVolume, error) {
	if path == "" || strings.HasPrefix(strings.ReplaceAll(path, `\`, "/"), "//") {
		return host.DirectoryVolume{}, os.ErrInvalid
	}
	if a.net.resolveFolderVolume != nil {
		return a.net.resolveFolderVolume(path)
	}
	return host.ResolveDirectoryVolume(path)
}

func (a *App) resolveSharedFolders(cfg guesttools.VMConfig, policy guestlink.FolderPathPolicy) (SharedFolderSettings, []guesttools.ResolvedSharedFolder) {
	settings := SharedFolderSettings{
		RequiredAgentVersion: guesttools.SharedFolderAgentVersion,
		Folders:              make([]SharedFolderInfo, len(cfg.SharedFolders)),
	}
	if len(cfg.SharedFolders) == 0 {
		return settings, nil
	}
	sharedDir := guestlink.CanonicalPolicyPath(cfg.SharedDir)
	volumes := make([]host.DirectoryVolume, len(cfg.SharedFolders))
	paths := make([]string, len(cfg.SharedFolders))
	ids := make(map[string]int, len(cfg.SharedFolders))
	names := make(map[string]int, len(cfg.SharedFolders))
	for i, folder := range cfg.SharedFolders {
		id, validID := guesttools.NormalizeFolderID(folder.ID)
		name := guesttools.SanitizeFolderName(folder.Name)
		info := SharedFolderInfo{
			ID: id, Name: name, HostPath: folder.HostPath, Writable: folder.Writable, Enabled: folder.Enabled,
		}
		vol, err := a.directoryVolume(folder.HostPath)
		volumes[i] = vol
		paths[i] = vol.CanonicalPath
		if paths[i] == "" {
			paths[i] = folder.HostPath
		}
		info.Issue = guestlink.FolderVolumeIssue(policy, vol, err)
		if err == nil {
			switch {
			case !strings.EqualFold(folder.VolumeGUID, vol.VolumeGUID):
				info.Issue = "volume_mismatch"
			case vol.CanonicalPath != folder.HostPath:
				info.Issue = "path_changed"
				paths[i] = folder.HostPath
			}
		}
		if !validID || name == "" {
			info.Issue = "blocked"
		}
		settings.Folders[i] = info
		ids[id]++
		names[strings.ToLower(name)]++
	}
	var resolved []guesttools.ResolvedSharedFolder
	for i := range settings.Folders {
		info := &settings.Folders[i]
		if info.Issue == "" {
			if guestlink.FolderPathsOverlap(paths[i], sharedDir) || ids[info.ID] > 1 || names[strings.ToLower(info.Name)] > 1 {
				info.Issue = "overlap"
			}
			for j, other := range paths {
				if i != j && guestlink.FolderPathsOverlap(paths[i], other) {
					info.Issue = "overlap"
					break
				}
			}
		}
		info.Available = info.Issue == ""
		if info.Available && info.Enabled {
			resolved = append(resolved, guesttools.ResolvedSharedFolder{
				ID: info.ID, Name: info.Name, RootPath: volumes[i].CanonicalPath,
				VolumeGUID: volumes[i].VolumeGUID, Writable: info.Writable,
			})
		}
	}
	return settings, resolved
}

func (a *App) validatedShareConfig(cfg guesttools.VMConfig) (guesttools.VMConfig, SharedFolderSettings) {
	return captureGuestRoot(a).validatedShareConfig(a, cfg)
}

func (root guestRoot) validatedShareConfig(a *App, cfg guesttools.VMConfig) (guesttools.VMConfig, SharedFolderSettings) {
	cfg = validatedDriveConfigForVolumes(cfg, shareableFixedDrives())
	if sharedDir := root.sharedDir(cfg.VMName); sharedDir != "" {
		cfg.SharedDir = sharedDir
	}
	if len(cfg.SharedFolders) == 0 {
		cfg.ResolvedFolders = nil
		cfg.VerifyFolderRoot = nil
		return cfg, SharedFolderSettings{
			RequiredAgentVersion: guesttools.SharedFolderAgentVersion, Folders: []SharedFolderInfo{},
		}
	}
	policy := guestlink.FolderPolicyForRoot(root.path)
	settings, resolved := a.resolveSharedFolders(cfg, policy)
	cfg.ResolvedFolders = resolved
	cfg.VerifyFolderRoot = func(root *os.Root, folder guesttools.ResolvedSharedFolder) error {
		opened, err := root.Open(".")
		if err != nil {
			return err
		}
		defer opened.Close()
		vol, err := host.ResolveOpenDirectoryVolume(folder.RootPath, opened)
		if err != nil {
			return err
		}
		if guestlink.FolderVolumeIssue(policy, vol, nil) != "" || !strings.EqualFold(vol.VolumeGUID, folder.VolumeGUID) ||
			vol.CanonicalPath != folder.RootPath {
			return os.ErrPermission
		}
		return nil
	}
	return cfg, settings
}

func (a *App) GetVMSharedFolderSettings(name string) (SharedFolderSettings, error) {
	detail, err := a.GetVMDetail(name)
	if err != nil {
		return SharedFolderSettings{}, err
	}
	unlock := a.lockGuestToolsVM(name)
	defer unlock()
	cfg, _, err := guesttools.ReadVMConfigStrict(detail.Directory)
	if err != nil {
		return SharedFolderSettings{}, fmt.Errorf("shared folder: corrupt_config")
	}
	if sharedDir := a.vmSharedDir(name); sharedDir != "" {
		cfg.SharedDir = sharedDir
	}
	settings, _ := a.resolveSharedFolders(cfg, a.folderPolicy())
	return settings, nil
}

func (a *App) AddVMSharedFolder(name, hostPath string) (SharedFolderSettings, error) {
	epoch := a.vmDeleteEpoch(name)
	detail, err := a.getVMDetail(name, epoch)
	if err != nil {
		return SharedFolderSettings{}, err
	}
	return a.changeVMSharedFolder(detail.Name, detail.Directory, "", "add", hostPath, epoch)
}

func (a *App) SetVMSharedFolderMode(name, folderID, mode string) (SharedFolderSettings, error) {
	if mode != "disabled" && mode != "ro" && mode != "rw" {
		return SharedFolderSettings{}, fmt.Errorf("shared folder: invalid_mode")
	}
	epoch := a.vmDeleteEpoch(name)
	detail, err := a.getVMDetail(name, epoch)
	if err != nil {
		return SharedFolderSettings{}, err
	}
	return a.changeVMSharedFolder(detail.Name, detail.Directory, folderID, mode, "", epoch)
}

func (a *App) RemoveVMSharedFolder(name, folderID string) (SharedFolderSettings, error) {
	epoch := a.vmDeleteEpoch(name)
	detail, err := a.getVMDetail(name, epoch)
	if err != nil {
		return SharedFolderSettings{}, err
	}
	return a.changeVMSharedFolder(detail.Name, detail.Directory, folderID, "remove", "", epoch)
}

func (a *App) changeVMSharedFolder(vmName, vmDir, folderID, action, hostPath string, epoch uint64) (SharedFolderSettings, error) {
	end, err := a.beginVMStart()
	if err != nil {
		return SharedFolderSettings{}, err
	}
	defer end()
	if vmDir == "" {
		return SharedFolderSettings{}, fmt.Errorf("VM %s has no directory", vmName)
	}
	srv, _, err := a.ensureGuestToolsBridge()
	if err != nil {
		return SharedFolderSettings{}, err
	}
	unlock := a.lockGuestToolsVM(vmName)
	defer unlock()
	if a.vmDeleteEpoch(vmName) != epoch {
		return SharedFolderSettings{}, os.ErrNotExist
	}
	if err := requireGuestToolsVM(vmDir); err != nil {
		return SharedFolderSettings{}, err
	}
	cfg, err := guesttools.Preferences(vmDir, vmName)
	if err != nil {
		return SharedFolderSettings{}, fmt.Errorf("shared folder: corrupt_config")
	}
	if sharedDir := a.vmSharedDir(vmName); sharedDir != "" {
		cfg.SharedDir = sharedDir
	}

	id, validID := guesttools.NormalizeFolderID(folderID)
	index := slices.IndexFunc(cfg.SharedFolders, func(folder guesttools.SharedFolderConfig) bool {
		return strings.EqualFold(folder.ID, id)
	})
	logMode := action
	switch action {
	case "add":
		volume, err := a.directoryVolume(hostPath)
		if issue := guestlink.FolderVolumeIssue(a.folderPolicy(), volume, err); issue != "" {
			return SharedFolderSettings{}, fmt.Errorf("shared folder: %s", issue)
		}
		names := make(map[string]bool, len(cfg.SharedFolders))
		ids := make(map[string]bool, len(cfg.SharedFolders))
		for _, folder := range cfg.SharedFolders {
			names[strings.ToLower(guesttools.SanitizeFolderName(folder.Name))] = true
			ids[strings.ToLower(folder.ID)] = true
		}
		baseName := filepath.Base(volume.CanonicalPath)
		for id = newSharedFolderID(baseName); ids[id]; {
			id = newSharedFolderID(baseName)
		}
		base := guesttools.SanitizeFolderName(baseName)
		if base == "" {
			base = id
		}
		display := base
		for n := 2; names[strings.ToLower(display)]; n++ {
			display = fmt.Sprintf("%s (%d)", base, n)
		}
		index = len(cfg.SharedFolders)
		cfg.SharedFolders = append(cfg.SharedFolders, guesttools.SharedFolderConfig{
			ID: id, Name: display, HostPath: volume.CanonicalPath, Enabled: true, VolumeGUID: volume.VolumeGUID,
		})
		logMode = "ro"
	case "remove", "disabled", "ro", "rw":
		if !validID || index < 0 {
			return SharedFolderSettings{}, fmt.Errorf("shared folder: not_found")
		}
		if action == "remove" {
			cfg.SharedFolders = slices.Delete(cfg.SharedFolders, index, index+1)
			logMode = "disabled"
		} else {
			cfg.SharedFolders[index].Enabled = action != "disabled"
			cfg.SharedFolders[index].Writable = action == "rw"
		}
	}
	validated, settings := a.validatedShareConfig(cfg)
	if (logMode == "ro" || logMode == "rw") && !settings.Folders[index].Available {
		return SharedFolderSettings{}, fmt.Errorf("shared folder: %s", settings.Folders[index].Issue)
	}
	if err := guesttools.SaveVMConfig(vmDir, cfg); err != nil {
		return SharedFolderSettings{}, err
	}
	if choice := guestChoice(a, vmName); cfg.IntegrationAllowed() && (choice == nil || *choice) {
		a.setGuestPeer(&validated, vmDir)
		srv.RegisterVM(validated)
	}
	a.emitVMLog(vmName, fmt.Sprintf("Shared folder id=%s mode=%s count=%d", id, logMode, len(cfg.SharedFolders)))
	a.emitStateChangedScope("vm")
	return settings, nil
}

// The VM configuration mutex and start observation share the VM's lifetime.
// inFlightStart and barrier are protected by App.mu, independently of the
// configuration lock held inside the driver's before-start hook.
type guestVMState struct {
	guestlink.Runtime
	inFlightStart int
	barrier       uint64
	choiceMu      sync.Mutex
}

func guestState(a *App, name string) *guestVMState {
	entry, _ := a.net.guestToolsConfigLocks.LoadOrStore(strings.ToLower(name), &guestVMState{})
	return entry.(*guestVMState)
}

func canRestoreGuest(a *App, srv *guesttools.Server) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !srv.Managed() || a.lifecycleSvc != nil && a.pluginMgr != nil
}

func (a *App) setGuestPeer(live *guesttools.VMConfig, dir string) {
	if fyRunMacOSHost() && isMacOSDriverID(live.DriverID) && live.QEMUPath == "" {
		live.QEMUPath, live.VMDir = a.activeQemuPath(), dir
	}
}

func publishGuest(a *App, srv *guesttools.Server, dir string, c *guesttools.VMConfig, live guesttools.VMConfig) (uint64, error) {
	a.setGuestPeer(&live, dir)
	key := vmKey(c.VMName)
	if choice := guestChoice(a, c.VMName); choice != nil && !*choice {
		return 0, guesttools.ErrIntegrationDisabled
	}
	state := guestState(a, c.VMName)
	return guestlink.Publish(srv, dir, c, live, &state.Runtime, func(since time.Time) bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.guestTools != srv {
			return true
		}
		if state.inFlightStart > 0 || a.vm.transitions[key] == "resuming" {
			return false
		}
		if a.lifecycleSvc == nil {
			return true
		}
		return a.vm.lastVMListErr == nil && a.vm.lastVMsAt.After(since) && a.vm.observed.Order > state.barrier && a.vm.live[key].State != "running"
	})
}

func guestChoice(a *App, name string) *bool {
	if builtin.GuestRotationPending(captureGuestRoot(a).path, name) {
		return new(false)
	}
	return savedGuestChoice(a, name)
}

func savedGuestChoice(a *App, name string) *bool {
	return builtin.SavedGuestChoice(a.currentPlugins().pluginMgr, captureGuestRoot(a).path, name)
}

func applyGuestChoice(a *App, key string) {
	ref, ok := driver.ParseVMRef(key)
	if !ok || ref.DriverID != driver.BuiltinReimsMacOSDriverID {
		return
	}
	root := captureGuestRoot(a)
	srv := a.currentGuestToolsServer()
	choice := savedGuestChoice(a, ref.Name)
	if choice == nil {
		return
	}
	if !*choice && srv != nil {
		srv.UnregisterVM(key)
	}
	end, err := root.admit(a)
	if err != nil {
		return
	}
	defer end()
	epoch := a.vmDeleteEpoch(ref.Name)
	vm, err := a.resolveVMInfoContext(a.baseCtx(), ref.DriverID, ref.Name)
	if err != nil || vm.Directory == "" {
		a.emitVMLog(ref.Name, "Guest Tools policy saved, could not resolve the VM to update its local configuration")
		return
	}
	unlock := a.lockGuestToolsVM(ref.Name)
	if a.vmDeleteEpoch(ref.Name) != epoch || requireGuestToolsVM(vm.Directory) != nil {
		unlock()
		return
	}
	var cfg guesttools.VMConfig
	if !*choice || builtin.GuestRotationPending(root.path, ref.Name) {
		cfg, err = guestlink.Configure(srv, vm.Directory, ref.Name, false, new(false))
		if err == nil {
			err = builtin.SetGuestRotation(root.path, ref.Name, false)
		}
	}
	if err == nil && *choice {
		cfg, err = guestlink.Enable(srv, vm.Directory, ref.Name)
	}
	unlock()
	if err != nil {
		a.emitVMLog(ref.Name, err.Error())
		return
	}
	if srv != nil && cfg.IntegrationAllowed() && vm.State == "running" {
		a.registerSavedGuestToolsConfig(root, srv, guestlink.Port(srv), ref.Name, vm.Directory, epoch)
	}
	a.emitStateChangedScope("vm")
}

// Destructive deletion retires both historical setting keys. Keeping the
// files preserves the association for a later re-registration.
func forgetGuestChoice(a *App, name string, keepFiles bool) error {
	if keepFiles {
		return nil
	}
	state := guestState(a, name)
	state.choiceMu.Lock()
	defer state.choiceMu.Unlock()
	return builtin.ForgetGuestChoice(a.currentPlugins().pluginMgr, captureGuestRoot(a).path, name)
}

func guestStartChoice(a *App, name string) *bool {
	// A stored opt-in belongs to the previous identity until an explicit
	// enable or installer has established this VM's local configuration.
	if choice := guestChoice(a, name); choice != nil && !*choice {
		return choice
	}
	return nil
}

func guestExit(a *App, key string) func(bool) {
	ref, ok := driver.ParseVMRef(key)
	if !ok || ref.DriverID != driver.BuiltinReimsMacOSDriverID {
		return func(bool) {}
	}
	return guestState(a, ref.Name).OnExit(a.currentGuestToolsServer(), key)
}
