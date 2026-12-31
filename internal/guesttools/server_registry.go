package guesttools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
	"golang.org/x/net/webdav"
)

// VMConfig is persisted per VM in <vmDir>/.reims-go-tools.json (0600) so the
// guest's Bearer token survives reims-go restarts without reinstalling Guest Tools.
type VMConfig struct {
	InstalledPort       int                  `json:"installed_port,omitempty"`
	NeedsReinstall      bool                 `json:"needs_reinstall,omitempty"`
	IntegrationEnabled  *bool                `json:"integration_enabled,omitempty"`
	PolicyGen           uint64               `json:"policy_gen,omitempty"`
	InstanceGen         uint64               `json:"instance_gen,omitempty"`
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

var ErrEndpointChanged = errors.New("Guest Tools endpoint unavailable, credentials revoked. Re-enable integration and reinstall Guest Tools")

var ErrIntegrationDisabled = errors.New("guest tools integration disabled")

// IntegrationAllowed treats an existing legacy token or share as opt-in.
// A missing file has no such evidence. Never infer consent from a port.
func (c VMConfig) IntegrationAllowed() bool {
	if c.IntegrationEnabled != nil {
		return *c.IntegrationEnabled
	}
	return c.Token != "" || c.SharedDir != "" || len(c.SharedFolders) > 0 || c.DriveSharingEnabled
}

// SetIntegration changes only the bridge identity, preserving user preferences.
func (c *VMConfig) SetIntegration(enabled bool) {
	if c.IntegrationEnabled == nil || *c.IntegrationEnabled != enabled || c.PolicyGen == 0 {
		c.PolicyGen++
		c.IntegrationEnabled = new(enabled)
	}
	if !enabled {
		c.Token = ""
		c.Port, c.InstalledPort = 0, 0
		c.ManagementInSock, c.ManagementOutSock = "", ""
		c.ManagementInPort, c.ManagementOutPort = 0, 0
	} else if c.Token == "" {
		var raw [32]byte
		rand.Read(raw[:])
		c.Token = hex.EncodeToString(raw[:])
	}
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

// Preferences never opts a VM in or changes an existing agent endpoint.
func Preferences(dir, name string) (VMConfig, error) {
	c, found, err := ReadVMConfigStrict(dir)
	if err != nil {
		return c, err
	}
	if !found {
		c.PreventSleep = true
		c.SetIntegration(false)
	}
	c.VMName = name
	return c, nil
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
		if !cfg.IntegrationAllowed() {
			return cfg, ErrIntegrationDisabled
		}
		legacy := cfg.IntegrationEnabled == nil
		cfg.SetIntegration(true)
		oldName, oldDir, oldPort := cfg.VMName, cfg.SharedDir, cfg.Port
		cfg.VMName = vmName
		if sharedDir != "" {
			cfg.SharedDir = sharedDir
		}
		if cfg.Port == 0 {
			cfg.Port = port
			if cfg.Port <= 0 {
				cfg.Port = DefaultPort
			}
		}
		cfg.InstalledPort = cfg.Port
		if legacy || oldName != cfg.VMName || oldDir != cfg.SharedDir || oldPort != cfg.Port {
			if err := SaveVMConfig(vmDir, cfg); err != nil {
				return VMConfig{}, err
			}
		}
		return cfg, nil
	}
	if port <= 0 {
		port = DefaultPort
	}
	cfg = VMConfig{
		VMName: vmName,
		Port:   port, InstalledPort: port,
		SharedDir:    sharedDir,
		PreventSleep: true,
	}
	cfg.SetIntegration(true)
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
	if cfg.IntegrationEnabled != nil && !*cfg.IntegrationEnabled {
		cfg.SetIntegration(false)
	} else if len(cfg.Token) < 32 && !(cfg.IntegrationEnabled == nil && cfg.Token == "" && cfg.IntegrationAllowed()) {
		return VMConfig{}, false, errors.New("Guest Tools config is missing a valid token")
	}
	if cfg.Token != "" {
		if cfg.InstalledPort == 0 {
			cfg.InstalledPort = cfg.Port
		}
		cfg.Port = cfg.InstalledPort
	}
	return cfg, true, nil
}

// SaveVMConfig persists cfg with restricted permissions.
func SaveVMConfig(vmDir string, cfg VMConfig) error {
	if _, err := os.Stat(vmDir); err != nil {
		return err
	}
	if cfg.IntegrationEnabled != nil && !*cfg.IntegrationEnabled {
		cfg.SetIntegration(false)
	}
	if cfg.InstalledPort != 0 {
		cfg.Port = cfg.InstalledPort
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

// All indexes and reservations are guarded by Server.mu.
type vmRegistry struct {
	retired         bool
	managed         bool
	policies        map[string]policyStamp
	deleted         map[string]uint64
	vms             map[string]*registeredVM // keyed by driver.VMRef.Key()
	byToken         map[string]*registeredVM
	preparing       map[string]uint64
	registrationGen uint64
	davCache        map[string]davCacheEntry
	manifests       map[string]map[*syncManifestCache]struct{} // canonical shared directory
}

func newVMRegistry() vmRegistry {
	return vmRegistry{
		policies: make(map[string]policyStamp), deleted: make(map[string]uint64),
		vms:       make(map[string]*registeredVM),
		byToken:   make(map[string]*registeredVM),
		preparing: make(map[string]uint64),
		davCache:  make(map[string]davCacheEntry),
		manifests: make(map[string]map[*syncManifestCache]struct{}),
	}
}

// updateSnapshot makes a private copy under the write lock. Only scalar
// fields may be changed in place on the returned copy.
func (vm *registeredVM) updateSnapshot() *vmSnapshot {
	next := *vm.vmSnapshot
	vm.vmSnapshot = &next
	return &next
}

// Ambiguous credentials fail closed. Only a duplicate token needs a scan
// when one of its owners leaves.
func (s *Server) removeTokenLocked(vm *registeredVM) {
	tok := vm.token
	ambiguous := s.byToken[tok] == nil
	delete(s.byToken, tok)
	if ambiguous {
		for _, other := range s.vms {
			if other != vm && other.token == tok {
				if s.byToken[tok] != nil {
					s.byToken[tok] = nil
					return
				}
				s.byToken[tok] = other
			}
		}
	}
}

func prepareMounts(cfg VMConfig, old *vmSnapshot) *vmMounts {
	m := &vmMounts{
		sharedDir: cfg.SharedDir, driveSharingEnabled: cfg.DriveSharingEnabled,
		sharedDriveRoots: configuredDriveRoots(cfg), driveVolumeGUIDs: maps.Clone(cfg.DriveVolumes),
		resolvedFolders: make(map[string]ResolvedSharedFolder, len(cfg.ResolvedFolders)),
	}
	if cfg.SharedDir != "" {
		create := true
		if old != nil && old.sharedDir == cfg.SharedDir && old.sharedRoot.Err == nil {
			// Never re-resolve a registered path through a replacement link.
			m.sharedRoot = old.sharedRoot
			_, err := os.Lstat(m.sharedRoot.Path)
			create = errors.Is(err, os.ErrNotExist)
		} else {
			m.sharedRoot = rootfs.ConfigureSharedRoot(cfg.SharedDir)
		}
		if create {
			if opened, err := rootfs.OpenSharedRoot(m.sharedRoot, true); err == nil {
				opened.Close()
			}
		}
	}
	for _, folder := range cfg.ResolvedFolders {
		id, ok := NormalizeFolderID(folder.ID)
		folder.Name = SanitizeFolderName(folder.Name)
		if !ok || id != folder.ID || folder.Name == "" || folder.RootPath == "" {
			continue
		}
		folder.Generation = 0
		if old != nil && old.token == cfg.Token {
			previous := old.resolvedFolders[id]
			folder.Generation = previous.Generation
			if folder != previous {
				folder.Generation = 0
			}
		}
		m.resolvedFolders[id] = folder
	}
	if old != nil && old.token == cfg.Token && old.sharedDir == m.sharedDir && old.sharedRoot.Err == nil &&
		old.driveSharingEnabled == m.driveSharingEnabled && maps.Equal(old.sharedDriveRoots, m.sharedDriveRoots) &&
		maps.Equal(old.driveVolumeGUIDs, m.driveVolumeGUIDs) && maps.Equal(old.resolvedFolders, m.resolvedFolders) {
		return old.vmMounts
	}
	return m
}

type policyStamp struct {
	policy, instance uint64
	disabled         bool
}

// Managed transports accept configuration refreshes only for active VMs.
// In particular an offline provisioning callback cannot activate a listener.
func (s *Server) ManageRegistrations() {
	s.mu.Lock()
	s.managed = true
	s.mu.Unlock()
}

func (s *Server) Managed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.managed
}

func (s *Server) allowedLocked(key string, cfg VMConfig) bool {
	stamp := s.policies[key]
	return !s.retired && cfg.IntegrationAllowed() && (cfg.PolicyGen > stamp.policy ||
		cfg.PolicyGen == stamp.policy && !stamp.disabled && cfg.InstanceGen >= stamp.instance)
}

// RegisterVM refreshes a registration. Standalone servers also support
// in-memory registration without opening a network socket.
func (s *Server) RegisterVM(cfg VMConfig) {
	if cfg.IntegrationEnabled != nil && !*cfg.IntegrationEnabled {
		s.Revoke(vmRegistryKey(cfg.DriverID, cfg.VMName), cfg.PolicyGen)
		return
	}
	_, _, _ = s.RegisterWithReceipt(cfg, false)
}

// ActivateVM atomically publishes an active VM and binds the first listener.
func (s *Server) ActivateVM(cfg VMConfig) (int, error) {
	port, _, err := s.RegisterWithReceipt(cfg, true)
	return port, err
}

// RegisterWithReceipt returns a stable lifetime ID. Refreshes still get a new
// regGen for request bookkeeping, but cannot invalidate process cleanup.
func (s *Server) RegisterWithReceipt(cfg VMConfig, active bool) (int, uint64, error) {
	key := vmRegistryKey(cfg.DriverID, cfg.VMName)
	if cfg.VMName == "" || cfg.Token == "" || !cfg.IntegrationAllowed() {
		return 0, 0, ErrIntegrationDisabled
	}
	s.mu.Lock()
	if !s.allowedLocked(key, cfg) || (!active && s.managed && s.vms[key] == nil) {
		s.mu.Unlock()
		return 0, 0, ErrIntegrationDisabled
	}
	gen, old := s.reserveLocked(key)
	s.mu.Unlock()
	return s.commitRegistration(key, gen, cfg, prepareMounts(cfg, old), active)
}

func (s *Server) reserveLocked(key string) (uint64, *vmSnapshot) {
	s.registrationGen++
	gen := s.registrationGen
	s.preparing[key] = gen
	var old *vmSnapshot
	if cur := s.vms[key]; cur != nil {
		old = cur.vmSnapshot
	}
	return gen, old
}

func (s *Server) commitRegistration(key string, gen uint64, cfg VMConfig, mounts *vmMounts, activate bool) (int, uint64, error) {
	defer s.cleanupClipFiles()
	s.folderAccessMu.Lock()
	defer s.folderAccessMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preparing[key] != gen || !s.allowedLocked(key, cfg) {
		return 0, 0, ErrIntegrationDisabled
	}
	delete(s.preparing, key)
	if activate {
		s.managed = true
		if _, err := s.startLocked(DefaultPort, cfg.InstalledPort); err != nil {
			return 0, 0, err
		}
	}
	stamp := policyStamp{policy: cfg.PolicyGen, instance: cfg.InstanceGen}
	prevStamp := s.policies[key]
	cur := s.vms[key]
	if cur != nil && (cur.token != cfg.Token || (prevStamp != (policyStamp{}) && prevStamp != stamp)) {
		s.unregisterVMLocked(key)
		cur = nil
	}
	s.policies[key] = stamp
	if cur == nil {
		var secret [32]byte
		rand.Read(secret[:])
		cur = &registeredVM{
			vmSnapshot: &vmSnapshot{key: key, name: cfg.VMName},
			vmDrop: vmDrop{
				hostDropToken: hex.EncodeToString(secret[:]),
				dropShares:    newDropShareStore(),
				drops:         newInputQueue[DropEvent](),
			},
			vmTextInput: vmTextInput{
				texts: newInputQueue[pendingTextInput](),
			},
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
	} else {
		if cur.vmMounts != mounts {
			s.pruneDAVLocked(cur, mounts, cfg.Token)
		}
		cur.updateSnapshot()

	}
	if cur.token != cfg.Token {
		cur.life, cur.cancel = context.WithCancel(context.Background())
		cur.lifeID = gen
		if _, exists := s.byToken[cfg.Token]; exists {
			s.byToken[cfg.Token] = nil
		} else {
			s.byToken[cfg.Token] = cur
		}
	}
	if cur.vmMounts != mounts {
		for id, folder := range mounts.resolvedFolders {
			if folder.Generation == 0 {
				s.folderGeneration++
				folder.Generation = s.folderGeneration
				mounts.resolvedFolders[id] = folder
			}
		}
		cur.vmMounts = mounts
	}
	// Even an identical registration starts a new receipt and sync lifetime.
	cur.regGen = gen
	s.removeManifestLocked(cur.manifest)
	cur.manifest = &syncManifestCache{directory: mounts.sharedRoot.Canonical}
	if dir := cur.manifest.directory; dir != "" {
		if s.manifests[dir] == nil {
			s.manifests[dir] = make(map[*syncManifestCache]struct{})
		}
		s.manifests[dir][cur.manifest] = struct{}{}
	}
	cur.fileClipboardReceipt = fileClipboardReceipt{}
	cur.token = cfg.Token
	cur.preventSleep = cfg.PreventSleep
	cur.hostDNSEnabled = cfg.HostDNSEnabled
	cur.guestTimezone = cfg.GuestTimezone
	cur.verifyDriveRoot = cfg.VerifyDriveRoot
	cur.verifyFolderRoot = cfg.VerifyFolderRoot
	return s.port, cur.lifeID, nil
}

func (s *Server) removeManifestLocked(cache *syncManifestCache) {
	if cache == nil || cache.directory == "" {
		return
	}
	group := s.manifests[cache.directory]
	delete(group, cache)
	if len(group) == 0 {
		delete(s.manifests, cache.directory)
	}
}

func (s *Server) pruneDAVLocked(vm *registeredVM, next *vmMounts, token string) {
	if vm.sharedDir != next.sharedDir || vm.token != token {
		delete(s.davCache, vm.key)
	}
	for drive, root := range vm.sharedDriveRoots {
		if !next.driveSharingEnabled || next.sharedDriveRoots[drive] != root || vm.token != token ||
			!strings.EqualFold(next.driveVolumeGUIDs[drive], vm.driveVolumeGUIDs[drive]) {
			delete(s.davCache, vm.key+"/drives/"+drive)
		}
	}
	for id, folder := range vm.resolvedFolders {
		if next.resolvedFolders[id].Generation != folder.Generation {
			delete(s.davCache, vm.key+"/folders/"+id)
		}
	}
}

// Effective matches the persisted policy and token to the live instance
// under the same lock used to revoke admission.
func (s *Server) Effective(cfg VMConfig) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key := vmRegistryKey(cfg.DriverID, cfg.VMName)
	vm, stamp := s.vms[key], s.policies[key]
	return s.listener != nil && vm != nil && vm.token == cfg.Token && s.byToken[cfg.Token] == vm &&
		stamp.policy == cfg.PolicyGen && stamp.instance == cfg.InstanceGen && !stamp.disabled
}

// Instance returns the cancellation boundary for the current running VM,
// and its server-local ID, independent of configuration refreshes.
func (s *Server) Instance(vmKey string) (context.Context, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key := normalizeVMRegistryKey(vmKey)
	if vm := s.vms[key]; vm != nil {
		return vm.life, vm.lifeID
	}
	return nil, 0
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

func (s *Server) UnregisterVMIfGen(vmKey string, gen uint64) bool {
	return gen != 0 && s.removeVM(vmKey, gen, 0, nil)
}

// UnregisterVMIfInstance survives same-process configuration refreshes.
func (s *Server) UnregisterVMIfInstance(vmKey string, id uint64) bool {
	return id != 0 && s.removeVM(vmKey, 0, id, nil)
}

func (s *Server) UnregisterVM(vmKey string) {
	s.removeVM(vmKey, 0, 0, nil)
}

// DeleteVM runs inside the VM deletion lease. A fresh config can start
// above this tombstone while previously issued snapshots stay invalid.
func (s *Server) DeleteVM(vmKey string) {
	key := normalizeVMRegistryKey(vmKey)
	s.mu.Lock()
	floor := s.policies[key].policy + 1
	s.deleted[key] = floor
	s.policies[key] = policyStamp{policy: floor, disabled: true}
	s.mu.Unlock()
	s.Revoke(key, floor)
}
func (s *Server) CreationFloor(vmKey string) uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deleted[normalizeVMRegistryKey(vmKey)]
}

// Revoke fences both already reserved and delayed registration attempts.
func (s *Server) Revoke(vmKey string, policy uint64) {
	s.removeVM(vmKey, 0, 0, &policy)
}

func (s *Server) removeVM(vmKey string, gen, instance uint64, policy *uint64) bool {
	key := normalizeVMRegistryKey(vmKey)
	defer s.cleanupClipFiles()
	s.mu.Lock()
	vm := s.vms[key]
	if gen != 0 && (vm == nil || vm.regGen != gen) || instance != 0 && (vm == nil || vm.lifeID != instance) || policy != nil && *policy < s.policies[key].policy {
		s.mu.Unlock()
		return false
	}
	if policy != nil {
		s.policies[key] = policyStamp{policy: *policy, disabled: true}
	} else if stamp := s.policies[key]; s.managed && vm != nil && stamp.instance != 0 {
		// A late snapshot from a stopped instance cannot start the next one.
		stamp.instance++
		s.policies[key] = stamp
	}
	relay := s.management[key]
	delete(s.management, key)
	s.unregisterVMLocked(key)
	// A standalone Start caller owns its socket. Desktop transports and
	// ActivateVM always release it when the last instance leaves.
	if len(s.vms) == 0 && (s.managed || policy != nil) {
		s.stopLocked()
	}
	s.mu.Unlock()
	if relay != nil {
		relay.close()
	}
	// Readers admitted before revocation may still hold a filesystem lease.
	s.folderAccessMu.Lock()
	s.folderAccessMu.Unlock()
	return true
}

func (s *Server) unregisterVMLocked(key string) {
	delete(s.preparing, key)
	if vm := s.vms[key]; vm != nil {
		vm.cancel()
		s.removeTokenLocked(vm)
		s.clearVMClipFilesLocked(key)
		s.removeManifestLocked(vm.manifest)
		s.pruneDAVLocked(vm, &vmMounts{}, "")
		vm.dropShares.clear()
		delete(s.vms, key)
	}
}
