package app

import (
	"fmt"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// DriveShareInfo describes one currently available internal fixed drive.
type DriveShareInfo struct {
	Drive    string `json:"drive"`
	Root     string `json:"root"`
	Selected bool   `json:"selected"`
	System   bool   `json:"system"`
}

// DriveShareSettings is the live, per-VM read-only drive sharing configuration.
type DriveShareSettings struct {
	Enabled              bool             `json:"enabled"`
	ReadOnly             bool             `json:"read_only"`
	RequiredAgentVersion int              `json:"required_agent_version"`
	Drives               []DriveShareInfo `json:"drives"`
}

func shareableFixedDrives() []host.Drive {
	all := host.ListDrives()
	out := make([]host.Drive, 0, len(all))
	for _, drive := range all {
		if drive.External {
			continue
		}
		if _, ok := guesttools.NormalizeDriveLetter(drive.Root); ok && drive.VolumeGUID != "" {
			out = append(out, drive)
		}
	}
	return out
}

func normalizeDriveSelection(available []host.Drive, selected []string) ([]string, error) {
	allowed := make(map[string]bool, len(available))
	for _, drive := range available {
		if letter, ok := guesttools.NormalizeDriveLetter(drive.Root); ok && !drive.External {
			allowed[letter] = true
		}
	}
	requested := make(map[string]bool, len(selected))
	for _, raw := range selected {
		letter, ok := guesttools.NormalizeDriveLetter(raw)
		if !ok {
			return nil, fmt.Errorf("invalid drive %q", raw)
		}
		if !allowed[letter] {
			return nil, fmt.Errorf("drive %s is not an available internal fixed drive", letter)
		}
		requested[letter] = true
	}
	out := []string{}
	for _, drive := range available {
		letter, _ := guesttools.NormalizeDriveLetter(drive.Root)
		if requested[letter] {
			out = append(out, letter)
		}
	}
	return out, nil
}

func validatedDriveConfigForVolumes(cfg guesttools.VMConfig, available []host.Drive) guesttools.VMConfig {
	selected := make(map[string]bool, len(cfg.SharedDrives))
	for _, raw := range cfg.SharedDrives {
		if letter, ok := guesttools.NormalizeDriveLetter(raw); ok {
			selected[letter] = true
		}
	}
	cfg.SharedDrives = []string{}
	cfg.DriveRoots = make(map[string]string)
	cfg.VerifyDriveRoot = verifyDriveRoot
	for _, drive := range available {
		if drive.External || drive.VolumeGUID == "" {
			continue
		}
		letter, _ := guesttools.NormalizeDriveLetter(drive.Root)
		expected := cfg.DriveVolumes[letter]
		if !selected[letter] || expected == "" || !strings.EqualFold(expected, drive.VolumeGUID) {
			continue
		}
		cfg.SharedDrives = append(cfg.SharedDrives, letter)
		cfg.DriveRoots[letter] = drive.Root
	}
	return cfg
}

func verifyDriveRoot(root *os.Root, path, guid string) error {
	opened, err := root.Open(".")
	if err != nil {
		return err
	}
	defer opened.Close()
	vol, err := host.ResolveOpenDirectoryVolume(path, opened)
	if err != nil {
		return err
	}
	if !vol.FixedInternal || !vol.IsVolumeRoot || !strings.EqualFold(vol.VolumeGUID, guid) {
		return os.ErrPermission
	}
	return nil
}

func selectedVolumeIdentities(available []host.Drive, selected []string) map[string]string {
	wanted := make(map[string]bool, len(selected))
	for _, letter := range selected {
		wanted[letter] = true
	}
	out := make(map[string]string)
	for _, drive := range available {
		letter, ok := guesttools.NormalizeDriveLetter(drive.Root)
		if ok && wanted[letter] && drive.VolumeGUID != "" {
			out[letter] = drive.VolumeGUID
		}
	}
	return out
}

func makeDriveShareSettings(cfg guesttools.VMConfig, available []host.Drive) DriveShareSettings {
	selected := make(map[string]bool, len(cfg.SharedDrives))
	for _, raw := range cfg.SharedDrives {
		if letter, ok := guesttools.NormalizeDriveLetter(raw); ok {
			selected[letter] = true
		}
	}
	settings := DriveShareSettings{
		Enabled: cfg.DriveSharingEnabled, ReadOnly: true,
		RequiredAgentVersion: guesttools.DriveShareAgentVersion, Drives: []DriveShareInfo{},
	}
	for _, drive := range available {
		if drive.External {
			continue
		}
		letter, ok := guesttools.NormalizeDriveLetter(drive.Root)
		if !ok {
			continue
		}
		expected := cfg.DriveVolumes[letter]
		identityMatches := expected != "" && strings.EqualFold(expected, drive.VolumeGUID)
		settings.Drives = append(settings.Drives, DriveShareInfo{
			Drive: letter, Root: drive.Root, Selected: selected[letter] && identityMatches, System: drive.System,
		})
	}
	return settings
}

// GetVMDriveShareSettings returns per-VM switches without creating Guest Tools config.
func (a *App) GetVMDriveShareSettings(name string) (DriveShareSettings, error) {
	detail, err := a.GetVMDetail(name)
	if err != nil {
		return DriveShareSettings{}, err
	}
	unlock := a.lockGuestToolsVM(name)
	defer unlock()
	cfg, _, err := guesttools.ReadVMConfigStrict(detail.Directory)
	if err != nil {
		return DriveShareSettings{}, err
	}
	return makeDriveShareSettings(cfg, shareableFixedDrives()), nil
}

// SetVMDriveShareSettings persists selected drive letters and applies access control immediately.
func (a *App) SetVMDriveShareSettings(name string, enabled bool, drives []string) (DriveShareSettings, error) {
	epoch := a.vmDeleteEpoch(name)
	detail, err := a.getVMDetail(name, epoch)
	if err != nil {
		return DriveShareSettings{}, err
	}
	if detail.Directory == "" {
		return DriveShareSettings{}, fmt.Errorf("VM %s has no directory", name)
	}
	available := shareableFixedDrives()
	normalized, err := normalizeDriveSelection(available, drives)
	if err != nil {
		return DriveShareSettings{}, err
	}
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		return DriveShareSettings{}, err
	}
	unlock := a.lockGuestToolsVM(name)
	defer unlock()
	if a.vmDeleteEpoch(name) != epoch {
		return DriveShareSettings{}, os.ErrNotExist
	}
	if err := requireGuestToolsVM(detail.Directory); err != nil {
		return DriveShareSettings{}, err
	}
	cfg, err := guesttools.LoadOrCreateVMConfig(detail.Directory, name, a.vmSharedDir(name), port)
	if err != nil {
		return DriveShareSettings{}, err
	}
	cfg.DriveSharingEnabled = enabled
	cfg.SharedDrives = normalized
	cfg.DriveVolumes = selectedVolumeIdentities(available, normalized)
	if err := guesttools.SaveVMConfig(detail.Directory, cfg); err != nil {
		return DriveShareSettings{}, err
	}
	if err := a.registerGuestToolsConfig(srv, detail.Directory, cfg); err != nil {
		return DriveShareSettings{}, err
	}
	a.emitVMLog(name, fmt.Sprintf("Read-only Windows drive sharing enabled=%v drives=%v", enabled, normalized))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return makeDriveShareSettings(cfg, available), nil
}
