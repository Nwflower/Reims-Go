package app

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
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

func pathContains(parent, child string) bool {
	parent = strings.ToLower(filepath.Clean(parent))
	child = strings.ToLower(filepath.Clean(child))
	return child == parent || strings.HasPrefix(child, strings.TrimRight(parent, string(os.PathSeparator))+string(os.PathSeparator))
}

func folderPathsOverlap(first, second string) bool {
	return first != "" && second != "" && (pathContains(first, second) || pathContains(second, first))
}

func canonicalPolicyPath(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if runtime.GOOS == "windows" {
		if volume, err := host.ResolveDirectoryVolume(abs); err == nil {
			return volume.CanonicalPath
		}
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

type folderPathPolicy struct {
	dataRoot string
	subtrees []string
	roots    []string
}

func (a *App) folderPolicy() folderPathPolicy {
	return folderPolicyForRoot(a.currentDataRoot())
}

func folderPolicyForRoot(dataRoot string) folderPathPolicy {
	profile := os.Getenv("USERPROFILE")
	systemDrive := os.Getenv("SystemDrive")
	policy := folderPathPolicy{
		dataRoot: canonicalPolicyPath(dataRoot),
		subtrees: []string{os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"),
			os.Getenv("ProgramData"), os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")},
		roots: []string{profile},
	}
	if systemDrive != "" {
		root := systemDrive + string(os.PathSeparator)
		policy.subtrees = append(policy.subtrees, filepath.Join(root, "Program Files"),
			filepath.Join(root, "Program Files (x86)"), filepath.Join(root, "ProgramData"))
		policy.roots = append(policy.roots, filepath.Join(root, "Users"))
	}
	if profile != "" {
		policy.subtrees = append(policy.subtrees, filepath.Join(profile, ".ssh"))
	}
	for i, path := range policy.subtrees {
		policy.subtrees[i] = canonicalPolicyPath(path)
	}
	for i, path := range policy.roots {
		policy.roots[i] = canonicalPolicyPath(path)
	}
	return policy
}

func (p folderPathPolicy) blocked(path string) bool {
	if filepath.Dir(path) == path || folderPathsOverlap(p.dataRoot, path) {
		return true
	}
	for _, tree := range p.subtrees {
		if folderPathsOverlap(tree, path) {
			return true
		}
	}
	for _, root := range p.roots {
		if root != "" && pathContains(path, root) {
			return true
		}
	}
	return false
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

func folderVolumeIssue(policy folderPathPolicy, vol host.DirectoryVolume, err error) string {
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil || !vol.FixedInternal || vol.IsVolumeRoot || (runtime.GOOS == "windows" && vol.VolumeGUID == "") ||
		policy.blocked(vol.CanonicalPath) {
		return "blocked"
	}
	return ""
}

func (a *App) resolveSharedFolders(cfg guesttools.VMConfig, policy folderPathPolicy) (SharedFolderSettings, []guesttools.ResolvedSharedFolder) {
	settings := SharedFolderSettings{
		RequiredAgentVersion: guesttools.SharedFolderAgentVersion,
		Folders:              make([]SharedFolderInfo, len(cfg.SharedFolders)),
	}
	if len(cfg.SharedFolders) == 0 {
		return settings, nil
	}
	sharedDir := canonicalPolicyPath(cfg.SharedDir)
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
		info.Issue = folderVolumeIssue(policy, vol, err)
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
			if folderPathsOverlap(paths[i], sharedDir) || ids[info.ID] > 1 || names[strings.ToLower(info.Name)] > 1 {
				info.Issue = "overlap"
			}
			for j, other := range paths {
				if i != j && folderPathsOverlap(paths[i], other) {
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
	policy := folderPolicyForRoot(root.path)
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
		if folderVolumeIssue(policy, vol, nil) != "" || !strings.EqualFold(vol.VolumeGUID, folder.VolumeGUID) ||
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
	srv, port, err := a.ensureGuestToolsBridge()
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
	cfg, configured, err := guesttools.ReadVMConfigStrict(vmDir)
	if err != nil {
		return SharedFolderSettings{}, fmt.Errorf("shared folder: corrupt_config")
	}
	cfg.VMName, cfg.Port = vmName, port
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
		if issue := folderVolumeIssue(a.folderPolicy(), volume, err); issue != "" {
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
	if !configured {
		initial, err := guesttools.LoadOrCreateVMConfig(vmDir, vmName, cfg.SharedDir, port)
		if err != nil {
			return SharedFolderSettings{}, err
		}
		cfg.Token, cfg.PreventSleep = initial.Token, initial.PreventSleep
		validated.Token, validated.PreventSleep = cfg.Token, cfg.PreventSleep
	}
	if err := guesttools.SaveVMConfig(vmDir, cfg); err != nil {
		return SharedFolderSettings{}, err
	}
	srv.RegisterVM(validated)
	a.emitVMLog(vmName, fmt.Sprintf("Shared folder id=%s mode=%s count=%d", id, logMode, len(cfg.SharedFolders)))
	a.emitStateChangedScope("vm")
	return settings, nil
}
