package guesttools

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/atomicfile"
	"github.com/Nwflower/reims-go/internal/driver"
	"golang.org/x/net/webdav"
)

// VMConfig is persisted per VM in <vmDir>/.reims-go-tools.json (0600) so the
// guest's Bearer token survives reims-go restarts without reinstalling Guest Tools.
type VMConfig struct {
	VMName              string               `json:"vm_name"`
	DriverID            string               `json:"driver_id,omitempty"`
	Token               string               `json:"token"`
	Port                int                  `json:"port"`
	SharedDir           string               `json:"shared_dir"`
	PreventSleep        bool                 `json:"prevent_sleep"`
	HostDNSEnabled      bool                 `json:"host_dns_enabled,omitempty"`
	DriveSharingEnabled bool                 `json:"drive_sharing_enabled"`
	SharedDrives        []string             `json:"shared_drives,omitempty"`
	DriveVolumes        map[string]string    `json:"drive_volumes,omitempty"`
	SharedFolders       []SharedFolderConfig `json:"shared_folders,omitempty"`
	GuestTimezone       string               `json:"guest_timezone,omitempty"`
	ManagementOutPort   int                  `json:"management_out_port,omitempty"`
	ManagementInPort    int                  `json:"management_in_port,omitempty"`
	ManagementOutSock   string               `json:"management_out_sock,omitempty"`
	ManagementInSock    string               `json:"management_in_sock,omitempty"`
	// Runtime-only peer verification context for management relay connections (never persisted).
	VMDir    string `json:"-"`
	QEMUPath string `json:"-"`
	// DriveRoots is a runtime-only test/platform override keyed by NormalizeDriveLetter.
	// Persisted configuration stores drive letters only, never arbitrary host roots.
	DriveRoots       map[string]string                          `json:"-"`
	VerifyDriveRoot  func(*os.Root, string, string) error       `json:"-"`
	ResolvedFolders  []ResolvedSharedFolder                     `json:"-"`
	VerifyFolderRoot func(*os.Root, ResolvedSharedFolder) error `json:"-"`
}

// GuestStatus summarizes live Guest Tools connection and capability state.
type GuestStatus struct {
	Connected           bool      `json:"connected"`
	MountMode           string    `json:"mount_mode,omitempty"` // "webdav" | "sync"
	DropMountDenied     bool      `json:"drop_mount_denied"`
	PreventSleep        bool      `json:"prevent_sleep"`
	SleepActive         bool      `json:"sleep_active"`
	AgentVersion        int       `json:"agent_version,omitempty"`
	LastSeen            time.Time `json:"last_seen,omitempty"`
	TimezoneApplied     string    `json:"timezone_applied,omitempty"`
	TimezoneHelperReady bool      `json:"timezone_helper_ready,omitempty"`
	TimezoneError       string    `json:"timezone_error,omitempty"`
	HostDNSEnabled      bool      `json:"host_dns_enabled"`
	HostDNSActive       bool      `json:"host_dns_active"`
	HostDNSReported     bool      `json:"host_dns_reported"`
	HostDNSConfigStale  bool      `json:"host_dns_config_stale"`
}

// LoadOrCreateVMConfig loads an existing per-VM Guest Tools config or generates
// a fresh 256-bit cryptographically random Bearer token.
func LoadOrCreateVMConfig(vmDir, vmName, sharedDir string, port int) (VMConfig, error) {
	if _, err := os.Stat(vmDir); err != nil {
		return VMConfig{}, err
	}
	cfg, configured, err := ReadVMConfigStrict(vmDir)
	if err != nil {
		return VMConfig{}, err
	}
	if configured {
		oldName, oldDir, oldPort := cfg.VMName, cfg.SharedDir, cfg.Port
		cfg.VMName = vmName
		if sharedDir != "" {
			cfg.SharedDir = sharedDir
		}
		if port > 0 {
			cfg.Port = port
		}
		if oldName != cfg.VMName || oldDir != cfg.SharedDir || oldPort != cfg.Port {
			if err := SaveVMConfig(vmDir, cfg); err != nil {
				return VMConfig{}, err
			}
		}
		return cfg, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return VMConfig{}, fmt.Errorf("generate guest tools token: %w", err)
	}
	if port <= 0 {
		port = DefaultPort
	}
	cfg = VMConfig{
		VMName:       vmName,
		Token:        hex.EncodeToString(raw[:]),
		Port:         port,
		SharedDir:    sharedDir,
		PreventSleep: true,
	}
	if err := SaveVMConfig(vmDir, cfg); err != nil {
		return VMConfig{}, err
	}
	return cfg, nil
}

// ReadVMConfig returns the saved Guest Tools config for a VM if configured.
func ReadVMConfig(vmDir string) (VMConfig, bool) {
	cfg, configured, _ := ReadVMConfigStrict(vmDir)
	return cfg, configured
}

// ReadVMConfigStrict distinguishes missing configuration from unreadable or invalid data.
func ReadVMConfigStrict(vmDir string) (VMConfig, bool, error) {
	if vmDir == "" {
		return VMConfig{}, false, nil
	}
	b, err := os.ReadFile(filepath.Join(vmDir, ConfigFileName))
	if errors.Is(err, os.ErrNotExist) {
		return VMConfig{}, false, nil
	}
	if err != nil {
		return VMConfig{}, false, fmt.Errorf("read Guest Tools config: %w", err)
	}
	var cfg VMConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return VMConfig{}, false, fmt.Errorf("decode Guest Tools config: %w", err)
	}
	if len(cfg.Token) < 32 {
		return VMConfig{}, false, errors.New("Guest Tools config is missing a valid token")
	}
	return cfg, true, nil
}

// LoadOrCreateVMConfigInRoot loads or creates the per-VM Guest Tools config
// strictly through the caller's verified directory handle.
func LoadOrCreateVMConfigInRoot(root *os.Root, vmName, sharedDir string, port int) (VMConfig, error) {
	if root == nil {
		return VMConfig{}, errors.New("VM directory root is nil")
	}
	cfg, configured, err := readVMConfigStrictInRoot(root)
	if err != nil {
		return VMConfig{}, err
	}
	if configured {
		oldName, oldDir, oldPort := cfg.VMName, cfg.SharedDir, cfg.Port
		cfg.VMName = vmName
		if sharedDir != "" {
			cfg.SharedDir = sharedDir
		}
		if port > 0 {
			cfg.Port = port
		}
		if oldName != cfg.VMName || oldDir != cfg.SharedDir || oldPort != cfg.Port {
			if err := saveVMConfigInRoot(root, cfg); err != nil {
				return VMConfig{}, err
			}
		}
		return cfg, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return VMConfig{}, fmt.Errorf("generate guest tools token: %w", err)
	}
	if port <= 0 {
		port = DefaultPort
	}
	cfg = VMConfig{
		VMName:       vmName,
		Token:        hex.EncodeToString(raw[:]),
		Port:         port,
		SharedDir:    sharedDir,
		PreventSleep: true,
	}
	if err := saveVMConfigInRoot(root, cfg); err != nil {
		return VMConfig{}, err
	}
	return cfg, nil
}

func readVMConfigStrictInRoot(root *os.Root) (VMConfig, bool, error) {
	b, err := root.ReadFile(ConfigFileName)
	if errors.Is(err, os.ErrNotExist) {
		return VMConfig{}, false, nil
	}
	if err != nil {
		return VMConfig{}, false, fmt.Errorf("read Guest Tools config: %w", err)
	}
	var cfg VMConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return VMConfig{}, false, fmt.Errorf("decode Guest Tools config: %w", err)
	}
	if len(cfg.Token) < 32 {
		return VMConfig{}, false, errors.New("Guest Tools config is missing a valid token")
	}
	return cfg, true, nil
}

func saveVMConfigInRoot(root *os.Root, cfg VMConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	var randBuf [8]byte
	_, _ = rand.Read(randBuf[:])
	tmpName := fmt.Sprintf("%s.%s.tmp", ConfigFileName, hex.EncodeToString(randBuf[:]))
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := root.Rename(tmpName, ConfigFileName); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return nil
}

// SaveVMConfig persists cfg with restricted permissions.
func SaveVMConfig(vmDir string, cfg VMConfig) error {
	if _, err := os.Stat(vmDir); err != nil {
		return err
	}
	return atomicfile.WriteJSON(filepath.Join(vmDir, ConfigFileName), cfg, 0o600)
}

func vmRegistryKey(driverID, name string) string { return driver.NewVMRef(driverID, name).Key() }

func normalizeVMRegistryKey(key string) string {
	if ref, ok := driver.ParseVMRef(key); ok {
		return ref.Key()
	}
	return vmRegistryKey("", key)
}

// RegisterVM publishes the VM's current Guest Tools configuration.
func (s *Server) RegisterVM(cfg VMConfig) {
	if cfg.VMName == "" || cfg.Token == "" {
		return
	}
	driveRoots := configuredDriveRoots(cfg)
	key := vmRegistryKey(cfg.DriverID, cfg.VMName)
	defer s.cleanupClipFiles()
	s.folderAccessMu.Lock()
	defer s.folderAccessMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.vms[key]
	var root sharedRoot
	if cfg.SharedDir != "" {
		if cur != nil && cur.sharedDir == cfg.SharedDir && cur.sharedRoot.err == nil {
			root = cur.sharedRoot
		} else {
			root = configureSharedRoot(cfg.SharedDir)
		}
		if opened, err := openSharedRoot(root, true); err == nil {
			opened.Close()
		}
	}
	if cur == nil {
		var secret [32]byte
		rand.Read(secret[:])
		cur = &registeredVM{
			hostDropToken: hex.EncodeToString(secret[:]),
			key:           key,
			name:          cfg.VMName,
			dropShares:    newDropShareStore(),
			dropActive:    make(map[string]*DropEvent),
			dropNotify:    make(chan struct{}),
			textActive:    make(map[string]*pendingTextInput),
			textNotify:    make(chan struct{}),
		}
		cur.dropDAVHandler = &webdav.Handler{
			Prefix: "/dav-drop/" + cur.name,
			FileSystem: &dropWebDAVFS{
				store:          cur.dropShares,
				allowClipboard: func() bool { return s.EffectiveClipboardPolicy(key).allowsHostToGuestFiles() },
			},
			LockSystem: webdav.NewMemLS(),
		}
		s.vms[key] = cur
	} else if cur.token != cfg.Token {
		cur.dropShares.revokeClipboard()
		s.clearVMClipFilesLocked(key)
		cur.windowReportGen = 0
		cur.windowReport = windowReport{}
		cur.clipboardDelivery = guestClipboardDelivery{}
	}
	folders := make(map[string]ResolvedSharedFolder, len(cfg.ResolvedFolders))
	for _, folder := range cfg.ResolvedFolders {
		id, ok := NormalizeFolderID(folder.ID)
		folder.Name = SanitizeFolderName(folder.Name)
		if !ok || id != folder.ID || folder.Name == "" || folder.RootPath == "" {
			continue
		}
		old, exists := cur.resolvedFolders[id]
		folder.Generation = old.Generation
		if !exists || old != folder || cur.token != cfg.Token {
			s.folderGeneration++
			folder.Generation = s.folderGeneration
		}
		folders[id] = folder
	}
	if entry, ok := s.davCache[key]; ok && entry.root != cfg.SharedDir {
		delete(s.davCache, key)
	}
	for davKey, entry := range s.davCache {
		if drive, ok := strings.CutPrefix(davKey, key+"/drives/"); ok &&
			(!cfg.DriveSharingEnabled || driveRoots[drive] != entry.root ||
				!strings.EqualFold(cfg.DriveVolumes[drive], cur.driveVolumeGUIDs[drive]) || cfg.Token != cur.token) {
			delete(s.davCache, davKey)
		}
		if id, ok := strings.CutPrefix(davKey, key+"/folders/"); ok &&
			folders[id].Generation != entry.generation {
			delete(s.davCache, davKey)
		}
	}
	s.registrationGen++
	cur.regGen = s.registrationGen
	cur.fileClipboardReceipt = fileClipboardReceipt{}
	cur.token = cfg.Token
	cur.sharedDir = cfg.SharedDir
	cur.sharedRoot = root
	cur.preventSleep = cfg.PreventSleep
	cur.hostDNSEnabled = cfg.HostDNSEnabled
	cur.guestTimezone = cfg.GuestTimezone
	cur.driveSharingEnabled = cfg.DriveSharingEnabled
	cur.sharedDriveRoots = driveRoots
	cur.driveVolumeGUIDs = cloneStringMap(cfg.DriveVolumes)
	cur.verifyDriveRoot = cfg.VerifyDriveRoot
	cur.resolvedFolders = folders
	cur.verifyFolderRoot = cfg.VerifyFolderRoot
}

// HasVM reports whether vmKey is registered with the bridge.
func (s *Server) HasVM(vmKey string) bool {
	return s.RegistrationGen(vmKey) > 0
}

// RegistrationGen returns the current registration generation for vmKey, or 0 if unregistered.
func (s *Server) RegistrationGen(vmKey string) uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if vm := s.vms[normalizeVMRegistryKey(vmKey)]; vm != nil {
		return vm.regGen
	}
	return 0
}

// UnregisterVMIfGen unregisters vmKey only when its current registration generation matches gen.
func (s *Server) UnregisterVMIfGen(vmKey string, gen uint64) bool {
	if gen == 0 {
		return false
	}
	key := normalizeVMRegistryKey(vmKey)
	defer s.cleanupClipFiles()
	s.folderAccessMu.Lock()
	defer s.folderAccessMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	vm := s.vms[key]
	if vm == nil || vm.regGen != gen {
		return false
	}
	s.unregisterVMLocked(key)
	return true
}

// UnregisterVM releases all host-side state owned by a deleted VM. In-flight
// requests retain only their own snapshot and fail authentication on retry.
func (s *Server) UnregisterVM(vmKey string) {
	key := normalizeVMRegistryKey(vmKey)
	defer s.cleanupClipFiles()
	s.folderAccessMu.Lock()
	defer s.folderAccessMu.Unlock()
	s.mu.Lock()
	relay := s.management[key]
	delete(s.management, key)
	s.unregisterVMLocked(key)
	s.mu.Unlock()
	if relay != nil {
		relay.close()
	}
}

func (s *Server) unregisterVMLocked(key string) {
	s.clearVMClipFilesLocked(key)
	if vm := s.vms[key]; vm != nil && vm.dropShares != nil {
		vm.dropShares.clear()
	}
	delete(s.vms, key)
	delete(s.davCache, key)
	for davKey := range s.davCache {
		if strings.HasPrefix(davKey, key+"/") {
			delete(s.davCache, davKey)
		}
	}
}
