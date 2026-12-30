package guesttools

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
	"github.com/Nwflower/reims-go/internal/host"
	"golang.org/x/net/webdav"
)

const (
	DefaultPort       = 19847
	MaxPort           = 19860
	MaxClipboardBytes = 16 << 20 // 16 MiB (supports Retina PNG screenshots)
	MaxClipboardFiles = 256
	MaxTextInputBytes = 1 << 20   // 1 MiB per injected text payload
	MaxUploadBytes    = 256 << 20 // 256 MiB
	MaxSharedFiles    = 2000
	MaxSharedDepth    = 8
	MaxLongPollSec    = 25
	ConfigFileName    = ".reims-go-tools.json"
)

const bridgeProtocolVersion = 4

// ErrGuestToolsNotConnected is returned when a guest-assisted operation
// requires a live Guest Tools agent inside macOS.
var ErrGuestToolsNotConnected = errors.New("guest tools not connected")

// ClipKind identifies the format carried in a clipboard payload.
type ClipKind string

const (
	ClipEmpty ClipKind = ""
	ClipText  ClipKind = "text"
	ClipFiles ClipKind = "files"
	ClipPNG   ClipKind = "png"
)

// ClipPayload holds a single clipboard item.
type ClipPayload struct {
	Kind  ClipKind
	Data  []byte
	Files []string
	// A text or image format read alongside Files while the clipboard was locked.
	companion *ClipPayload
}

func withClipboardFiles(files []string, content ClipPayload) ClipPayload {
	if len(files) == 0 {
		return content
	}
	payload := ClipPayload{Kind: ClipFiles, Files: files}
	if content.Kind != ClipEmpty {
		payload.companion = &content
	}
	return payload
}

// Clipboard abstracts host OS clipboard reads/writes for testing.
type Clipboard interface {
	ReadText() (string, error)
	WriteText(text string) error
	Read() (ClipPayload, error)
	WritePNG(pngBytes []byte) error
	SequenceNumber() uint32
}

type pendingTextInput struct {
	id     string
	text   string
	ackCh  chan struct{}
	doneCh chan struct{}
}

type pendingClipOverride struct {
	text     string
	hash     string
	servedCh chan struct{}
}

type registeredVM struct {
	key                  string
	name                 string
	regGen               uint64
	token                string
	hostBluetoothEnabled bool

	vmMounts
	vmDNS
	vmTimezone
	vmClipboard
	vmDrop
	vmTextInput
	vmAgentStatus
}

type vmMounts struct {
	sharedDir           string
	sharedRoot          rootfs.SharedRoot
	driveSharingEnabled bool
	sharedDriveRoots    map[string]string
	driveVolumeGUIDs    map[string]string
	verifyDriveRoot     func(*os.Root, string, string) error
	resolvedFolders     map[string]ResolvedSharedFolder
	verifyFolderRoot    func(*os.Root, ResolvedSharedFolder) error
	mountMode           string
	dropMountDenied     bool
}

type vmDNS struct {
	hostDNSEnabled     bool
	hostDNSActive      bool
	hostDNSReported    bool
	hostDNSConfigStale bool
}

type vmTimezone struct {
	guestTimezone       string
	timezoneApplied     string
	timezoneHelperReady bool
	timezoneError       string
}

type vmClipboard struct {
	clipboardDelivery    guestClipboardDelivery
	fileClipboardReceipt fileClipboardReceipt
	clipOverride         *pendingClipOverride
}

type vmDrop struct {
	hostDropToken  string
	dropShares     *dropShareStore
	dropDAVHandler *webdav.Handler
	drops          inputQueue[DropEvent]
}

type vmTextInput struct {
	injectMu sync.Mutex
	textSeq  uint64
	texts    inputQueue[pendingTextInput]
}

type vmAgentStatus struct {
	preventSleep    bool
	sleepActive     bool
	lastStatus      time.Time
	agentVersion    int
	lastSeen        time.Time
	windowReportGen uint64
	windowReport    windowReport
}

// Server serves the token-authenticated host ↔ guest bridge over 127.0.0.1
// (reachable from QEMU SLIRP guests as http://10.0.2.2:<port>).
type Server struct {
	mu               sync.RWMutex
	management       map[string]*managementRelay
	fileMu           sync.Mutex
	clipWriteMu      sync.Mutex
	clipArchiveMu    sync.Mutex
	clip             Clipboard
	clipFileStaging  clipFileStaging
	vms              map[string]*registeredVM // keyed by driver.VMRef.Key()
	davCache         map[string]davCacheEntry
	folderAccessMu   sync.RWMutex
	folderGeneration uint64
	registrationGen  uint64
	nextWindowGen    uint64
	dynamicRoutes    map[string]http.HandlerFunc
	clipboardActive  bool
	globalClipPolicy ClipboardPolicy
	vmClipPolicies   map[string]ClipboardPolicy
	watcherCount     atomic.Int32
	clipStatsH2G     uint64
	clipFilesApplied atomic.Uint64
	clipStatsG2H     uint64
	clipStatsErr     uint64
	port             int
	listener         net.Listener
	httpSrv          *http.Server
	watchCancel      context.CancelFunc
	clipNotify       chan struct{}
	dropPasteSettle  time.Duration
	onDropPaste      func(ctx context.Context, vmKey, vmName, dropID string, displayIndex int, normX, normY float64, activateClick bool, commandKey string, focusWait time.Duration) error
	onDropAck        func(vmKey, vmName string, ack DropEventAck)
	onHostDrop       func(vmKey, vmName string, req HostDropRequest) (HostDropResult, error)
	onHostText       func(vmKey, vmName, text string)
	hostDNSConfig    HostDNSConfig
	hostDNS          hostDNS
}

// NewServer constructs a Guest Tools HTTP bridge with clipboard active by default.
// Pass nil for clip to use the host OS clipboard.
func NewServer(clip Clipboard) *Server {
	if clip == nil {
		clip = &OSClipboard{}
	}
	s := &Server{
		clip:             clip,
		vms:              make(map[string]*registeredVM),
		davCache:         make(map[string]davCacheEntry),
		dynamicRoutes:    make(map[string]http.HandlerFunc),
		clipboardActive:  true,
		globalClipPolicy: DefaultClipboardPolicy(),
		vmClipPolicies:   make(map[string]ClipboardPolicy),
		clipNotify:       make(chan struct{}),
		hostDNS:          defaultHostDNS,
	}
	s.dynamicRoutes["/v1/clipboard"] = s.handleClipboard
	s.dynamicRoutes[fileClipboardAppliedPath] = s.handleFileClipboardApplied
	return s
}

// Start binds the bridge on 127.0.0.1 starting from preferredPort (default
// 19847..19860, or ephemeral 0 when preferredPort == -1 for tests).
func (s *Server) Start(preferredPort int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.port, nil
	}
	var ln net.Listener
	var err error
	if preferredPort < 0 {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	} else {
		start := preferredPort
		if start == 0 {
			start = DefaultPort
		}
		for p := start; p <= MaxPort; p++ {
			ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
			if err == nil {
				break
			}
		}
		if ln == nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
	}
	if err != nil {
		return 0, fmt.Errorf("listen guest tools server: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return 0, errors.New("unexpected listener addr")
	}
	s.listener = ln
	s.port = tcpAddr.Port
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/ping", s.handlePing)
	mux.HandleFunc("/v1/config", s.handleConfig)
	mux.HandleFunc(activeWindowPath, s.handleActiveWindow)
	mux.HandleFunc("/v1/folders", s.handleFolders)
	mux.HandleFunc("/v1/status", s.handleStatus)
	mux.HandleFunc("/v1/dns-query", s.handleDNSQuery)
	mux.HandleFunc(hostBluetoothPath, s.dispatchDynamicRoute(hostBluetoothPath, "host-bluetooth"))
	mux.HandleFunc("/v1/clipboard", s.dispatchDynamicRoute("/v1/clipboard", "clipboard"))
	mux.HandleFunc(clipboardAppliedPath, s.handleClipboardApplied)
	mux.HandleFunc(fileClipboardAppliedPath, s.dispatchDynamicRoute(fileClipboardAppliedPath, "clipboard"))
	mux.HandleFunc("/v1/text-input", s.handleTextInput)
	mux.HandleFunc("/v1/text-input/ack", s.handleTextInputAck)
	mux.HandleFunc("/v1/drop-events", s.handleDropEvents)
	mux.HandleFunc("/v1/drop-events/ack", s.handleDropEventsAck)
	mux.HandleFunc("/v1/drop-events/paste", s.handleDropEventsPaste)
	mux.HandleFunc("/v1/drop-file", s.handleDropFile)
	mux.HandleFunc("/dav-drop/", s.handleDropWebDAV)
	mux.HandleFunc("/v1/host-drop", s.handleHostDrop)
	mux.HandleFunc("/v1/host-text", s.handleHostText)
	mux.HandleFunc("/v1/files", s.handleListFiles)
	mux.HandleFunc("/v1/file", s.handleFile)
	mux.HandleFunc("/dav/", s.handleWebDAV)
	mux.HandleFunc("/dav-folders/", s.handleFolderWebDAV)
	s.httpSrv = &http.Server{
		Handler:           localSecurityMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if s.clipboardActive {
		watchCtx, watchCancel := context.WithCancel(context.Background())
		s.watchCancel = watchCancel
		s.watcherCount.Add(1)
		go s.watchClipboardLoop(watchCtx)
	}
	// Close may clear s.httpSrv before this goroutine runs; serve the copy.
	hs := s.httpSrv
	go func() {
		_ = hs.Serve(ln)
	}()
	return s.port, nil
}

func (s *Server) dispatchDynamicRoute(routePath, feature string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		h := s.dynamicRoutes[routePath]
		s.mu.RUnlock()
		if h == nil {
			writeFeatureDisabled(w, feature)
			return
		}
		h(w, r)
	}
}

func (s *Server) Port() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.port
}

func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	cancel := s.watchCancel
	s.httpSrv = nil
	s.listener = nil
	s.port = 0
	s.watchCancel = nil
	relays := s.management
	s.management = nil
	s.clearAllClipFilesLocked()
	for _, vm := range s.vms {
		vm.windowReportGen = 0
		vm.windowReport = windowReport{}
		vm.clipboardDelivery = guestClipboardDelivery{}
		vm.fileClipboardReceipt = fileClipboardReceipt{}
	}
	s.mu.Unlock()
	s.cleanupClipFiles()
	for _, relay := range relays {
		relay.close()
	}
	if cancel != nil {
		cancel()
	}
	s.broadcastClipChange()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// SetPreventSleep updates the desired prevent-sleep state for a registered VM.
func (s *Server) SetPreventSleep(vmName string, enabled bool) {
	vmName = normalizeVMRegistryKey(vmName)
	s.mu.Lock()
	if vm := s.vms[vmName]; vm != nil {
		vm.preventSleep = enabled
	}
	s.mu.Unlock()
}

// IsConnected reports whether the guest agent has authenticated within maxAge.
func (s *Server) IsConnected(vmName string, maxAge time.Duration) bool {
	return s.Status(vmName, maxAge).Connected
}

// Status returns the live connection, mount mode, and prevent-sleep status of vmName.
func (s *Server) Status(vmName string, maxAge time.Duration) GuestStatus {
	vmName = normalizeVMRegistryKey(vmName)
	s.mu.RLock()
	defer s.mu.RUnlock()
	vm := s.vms[vmName]
	if vm == nil {
		return GuestStatus{}
	}
	connected := !vm.lastSeen.IsZero() && time.Since(vm.lastSeen) <= maxAge
	freshStatus := connected && time.Since(vm.lastStatus) <= maxAge
	var timezone, timezoneError string
	if freshStatus {
		timezone = vm.timezoneApplied
		timezoneError = vm.timezoneError
	}
	dnsReported := freshStatus && vm.hostDNSReported
	return GuestStatus{
		HostDNSEnabled:      vm.hostDNSEnabled,
		HostDNSActive:       dnsReported && vm.hostDNSActive,
		HostDNSReported:     dnsReported,
		HostDNSConfigStale:  dnsReported && vm.hostDNSConfigStale,
		Connected:           connected,
		MountMode:           vm.mountMode,
		DropMountDenied:     freshStatus && vm.dropMountDenied,
		PreventSleep:        vm.preventSleep,
		SleepActive:         connected && vm.sleepActive,
		AgentVersion:        vm.agentVersion,
		LastSeen:            vm.lastSeen,
		TimezoneApplied:     timezone,
		TimezoneHelperReady: freshStatus && vm.timezoneHelperReady,
		TimezoneError:       timezoneError,
	}
}

func (s *Server) touchLastSeen(vmName string) {
	vmName = normalizeVMRegistryKey(vmName)
	s.mu.Lock()
	if vm := s.vms[vmName]; vm != nil {
		vm.lastSeen = time.Now()
	}
	s.mu.Unlock()
}

func bearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	token, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(token)
}

func (s *Server) authenticate(r *http.Request) *registeredVM {
	tok := bearerToken(r)
	if tok == "" {
		_, pass, _ := r.BasicAuth()
		tok = strings.TrimSpace(pass)
	}
	return s.authenticateToken(tok)
}

func (s *Server) authenticateToken(tok string) *registeredVM {
	if tok == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, vm := range s.vms {
		if len(vm.token) == len(tok) && subtle.ConstantTimeCompare([]byte(vm.token), []byte(tok)) == 1 {
			vm.lastSeen = time.Now()
			// A snapshot of the plain fields only: copying *vm would copy
			// injectMu and alias the text queues. Handlers that need the
			// queues look the live VM up again by name under s.mu.
			cp := registeredVM{
				key:    vm.key,
				name:   vm.name,
				regGen: vm.regGen,
				token:  vm.token,
				vmMounts: vmMounts{
					sharedDir:           vm.sharedDir,
					sharedRoot:          vm.sharedRoot,
					driveSharingEnabled: vm.driveSharingEnabled,
					sharedDriveRoots:    cloneStringMap(vm.sharedDriveRoots),
					driveVolumeGUIDs:    cloneStringMap(vm.driveVolumeGUIDs),
					resolvedFolders:     maps.Clone(vm.resolvedFolders),
					mountMode:           vm.mountMode,
				},
				vmDNS: vmDNS{
					hostDNSEnabled: vm.hostDNSEnabled,
				},
				vmTimezone: vmTimezone{
					guestTimezone: vm.guestTimezone,
				},
				vmDrop: vmDrop{
					dropDAVHandler: vm.dropDAVHandler,
				},
				vmAgentStatus: vmAgentStatus{
					preventSleep:    vm.preventSleep,
					sleepActive:     vm.sleepActive,
					agentVersion:    vm.agentVersion,
					lastSeen:        vm.lastSeen,
					windowReportGen: vm.windowReportGen,
				},
			}
			return &cp
		}
	}
	return nil
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	caps := []string{"webdav", "prevent-sleep", "text-input", "drive-shares-readonly", "custom-folders", "drop-events", "drop-webdav", "drop-paste"}
	if policy := s.EffectiveClipboardPolicy(vm.key); policy.Enabled {
		if policy.allowsHostToGuestFiles() {
			caps = append(caps, "clipboard-files")
		}
		caps = append([]string{"clipboard-text", "clipboard-longpoll"}, caps...)
		if policy.SyncImages {
			caps = append([]string{"clipboard-png"}, caps...)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":           true,
		"vm":           vm.name,
		"version":      bridgeProtocolVersion,
		"capabilities": caps,
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	policy := s.EffectiveClipboardPolicy(vm.key)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"vm":                       vm.name,
		"window_report_generation": vm.windowReportGen,
		"prevent_sleep":            vm.preventSleep,
		"webdav_drop_path":         "/dav-drop/" + vm.name + "/",
		"host_dns_enabled":         vm.hostDNSEnabled,
		"timezone":                 effectiveTimezone(vm.guestTimezone),
		"webdav_path":              "/dav/" + vm.name + "/",
		"shared_drives":            enabledDriveLetters(vm),
		"shared_folders_count":     len(vm.resolvedFolders),
		"clipboard_enabled":        policy.Enabled,
		"clipboard_direction":      policy.Direction,
		"clipboard_sync_images":    policy.SyncImages,
		"clipboard_max_bytes":      policy.MaxImageBytes,
		"clipboard_sync_files":     policy.Enabled && policy.SyncFiles,
		"clipboard_max_file_bytes": policy.MaxFileBytes,
		"clipboard_upload_files":   policy.allowsGuestToHostFiles() && s.clipboardFileUploadsAvailable(),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		MountMode           string `json:"mount_mode"`
		DropMountDenied     bool   `json:"drop_mount_denied"`
		SleepActive         bool   `json:"sleep_active"`
		AgentVersion        int    `json:"agent_version"`
		TimezoneApplied     string `json:"timezone_applied"`
		TimezoneHelperReady bool   `json:"timezone_helper_ready"`
		TimezoneError       string `json:"timezone_error"`
		HostDNSActive       *bool  `json:"host_dns_active"`
		HostDNSConfigStale  bool   `json:"host_dns_config_stale"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.MountMode))
	if mode != "webdav" && mode != "sync" {
		mode = ""
	}
	if !host.ValidateIANATimezone(req.TimezoneApplied) {
		req.TimezoneApplied = ""
	}
	s.mu.Lock()
	if cur := s.vms[vm.key]; cur != nil && cur.token == vm.token {
		now := time.Now()
		cur.lastSeen = now
		cur.lastStatus = now
		if mode != "" {
			cur.mountMode = mode
		}
		cur.dropMountDenied = req.DropMountDenied
		cur.sleepActive = req.SleepActive
		cur.hostDNSReported = req.HostDNSActive != nil
		cur.hostDNSActive = cur.hostDNSReported && *req.HostDNSActive
		cur.hostDNSConfigStale = req.HostDNSConfigStale
		cur.timezoneApplied = req.TimezoneApplied
		cur.timezoneHelperReady = req.TimezoneHelperReady
		cur.timezoneError = req.TimezoneError
		if req.AgentVersion > 0 {
			cur.agentVersion = req.AgentVersion
		}
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}
