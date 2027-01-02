package builtin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/privsock"
)

// FyRun network mode values emitted by FyRunLaunchIntent.
const (
	FyRunNetModeNAT    = "nat"
	FyRunNetModeBridge = "bridge"
	FyRunNetModeOff    = "off"
)

// FyRunMediaMount describes an extra NVMe disk attachment (`--nvme-extra`),
// avoiding virtio-blk for macOS guests (such as read-only REIMSTOOLS media).
type FyRunMediaMount struct {
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only"`
	Label    string `json:"label,omitempty"`
}

// Validate checks that m can be safely passed to FyRun `--nvme-extra`.
func (m FyRunMediaMount) Validate() error {
	p := strings.TrimSpace(m.Path)
	if p == "" {
		return errors.New("extra NVMe mount requires a non-empty path")
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("extra NVMe mount %q contains control characters", m.Path)
	}
	if strings.HasSuffix(p, ",ro") || strings.HasSuffix(p, ",rw") {
		return fmt.Errorf("extra NVMe mount %q must not embed mode suffix; use ReadOnly instead", m.Path)
	}
	return nil
}

// FyRunPortForward describes a loopback port-forwarding rule (`--port-forward`).
type FyRunPortForward struct {
	HostAddress string `json:"host_address,omitempty"`
	HostPort    int    `json:"host_port"`
	GuestPort   int    `json:"guest_port"`
	Protocol    string `json:"protocol,omitempty"`
	Purpose     string `json:"purpose,omitempty"`
}

// Validate enforces loopback-only host binding and valid port bounds.
func (p FyRunPortForward) Validate() error {
	if p.HostAddress != "" && p.HostAddress != "127.0.0.1" {
		return fmt.Errorf("FyRun port forward host address must be 127.0.0.1, got %q", p.HostAddress)
	}
	if p.Protocol != "" && p.Protocol != "tcp" && p.Protocol != "udp" {
		return fmt.Errorf("unsupported FyRun port forward protocol %q", p.Protocol)
	}
	if p.HostPort < 1 || p.HostPort > 65535 || p.GuestPort < 1 || p.GuestPort > 65535 {
		return fmt.Errorf("invalid FyRun port forward %d->%d", p.HostPort, p.GuestPort)
	}
	return nil
}

// FlagValue formats p for FyRun's `--port-forward` flag (`127.0.0.1:<host>:<guest>`).
func (p FyRunPortForward) FlagValue() string {
	addr := p.HostAddress
	if addr == "" {
		addr = "127.0.0.1"
	}
	return fmt.Sprintf("%s:%d:%d", addr, p.HostPort, p.GuestPort)
}

// FyRunLaunchRequest supplies the VM launch context used by builtin plugins
// to synthesize a structured FyRun launch intent without QEMU argv strings.
type FyRunLaunchRequest struct {
	VMName            string
	VMDir             string
	DriverID          string
	ExtraArgs         string
	AttachGuestTools  bool
	RuntimeCaps       []string
	WindowTitle       string
	DisplayResolution string
	Headless          bool
	NetworkEnabled    *bool
	MACAddress        string
	SSHPort           int
	Intents           []plugin.StartIntent
}

// FyRunLaunchIntent is the typed, QEMU-free launch contribution produced by
// builtin plugins (Guest Tools, Npcap Bridge, Input/IME, Window/Display) for
// a FyRun macOS VM launch.
type FyRunLaunchIntent struct {
	ExtraNVMe            []FyRunMediaMount  `json:"extra_nvme,omitempty"`
	PortForwards         []FyRunPortForward `json:"port_forwards,omitempty"`
	GatewayHostPort      int                `json:"gateway_host_port,omitempty"`
	GuestToolsEnabled    bool               `json:"guest_tools_enabled,omitempty"`
	BridgeSwitchEndpoint string             `json:"bridge_switch_endpoint,omitempty"`
	NetworkMode          string             `json:"network_mode,omitempty"`
	MACAddress           string             `json:"mac_address,omitempty"`
	WindowTitle          string             `json:"window_title,omitempty"`
	DisplayResolution    string             `json:"display_resolution,omitempty"`
	Env                  map[string]string  `json:"env,omitempty"`
	Warnings             []string           `json:"warnings,omitempty"`

	cleanupMu sync.Mutex
	cleanups  []func()
	cleanedUp bool
}

// OnCleanup registers a teardown callback that runs in LIFO order when
// Cleanup is invoked (on launch failure or VM stop). If Cleanup has already
// run, fn is executed immediately so late registrations never leak.
func (i *FyRunLaunchIntent) OnCleanup(fn func()) {
	if i == nil || fn == nil {
		return
	}
	i.cleanupMu.Lock()
	if i.cleanedUp {
		i.cleanupMu.Unlock()
		fn()
		return
	}
	i.cleanups = append(i.cleanups, fn)
	i.cleanupMu.Unlock()
}

// Cleanup tears down all host resources acquired while building this intent
// (such as Guest Tools server registrations and Npcap bridge handles) in
// reverse acquisition order. Cleanup is safe to call concurrently and is
// idempotent.
func (i *FyRunLaunchIntent) Cleanup() {
	if i == nil {
		return
	}
	i.cleanupMu.Lock()
	if i.cleanedUp {
		i.cleanupMu.Unlock()
		return
	}
	i.cleanedUp = true
	fns := i.cleanups
	i.cleanups = nil
	i.cleanupMu.Unlock()

	for idx := len(fns) - 1; idx >= 0; idx-- {
		if fns[idx] != nil {
			fns[idx]()
		}
	}
}

// NetModeFlag returns the `--net-mode` value for FyRun (`nat`, `switch:<endpoint>`,
// or empty when networking is disabled).
func (i *FyRunLaunchIntent) NetModeFlag() string {
	if i == nil {
		return ""
	}
	switch i.NetworkMode {
	case FyRunNetModeBridge:
		ep := strings.TrimSpace(i.BridgeSwitchEndpoint)
		if ep == "" {
			return ""
		}
		if strings.HasPrefix(ep, "switch:") {
			return ep
		}
		return "switch:" + ep
	case FyRunNetModeNAT:
		return FyRunNetModeNAT
	default:
		return ""
	}
}

// EnvList returns the sorted KEY=VALUE environment entries contributed by
// builtin and external plugins.
func (i *FyRunLaunchIntent) EnvList() []string {
	if i == nil || len(i.Env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(i.Env))
	for k := range i.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+i.Env[k])
	}
	return out
}

// FyRunAdapter translates active builtin plugin state and host callbacks into
// a typed FyRunLaunchIntent with structured cleanup callbacks.
type FyRunAdapter struct {
	Registry  *plugin.Registry
	Callbacks HostCallbacks
}

// BuildLaunchIntent evaluates Guest Tools, Npcap Bridge, Display/Window, and
// plugin StartIntents for a FyRun VM launch. If any step fails, all previously
// acquired resources are cleaned up before returning the error.
func (a *FyRunAdapter) BuildLaunchIntent(ctx context.Context, req FyRunLaunchRequest) (*FyRunLaunchIntent, error) {
	if a == nil {
		return nil, errors.New("FyRunAdapter is nil")
	}
	if strings.TrimSpace(req.VMName) == "" {
		return nil, errors.New("FyRun launch intent requires VMName")
	}
	if strings.TrimSpace(req.VMDir) == "" {
		return nil, errors.New("FyRun launch intent requires VMDir")
	}
	if req.DriverID == "" {
		req.DriverID = IDDriverReimsMacOS
	}

	intent := &FyRunLaunchIntent{
		Env: map[string]string{},
	}
	ok := false
	defer func() {
		if !ok {
			intent.Cleanup()
		}
	}()

	if err := a.applyDisplay(req, intent); err != nil {
		return nil, err
	}
	if req.DriverID == IDDriverReimsMacOS {
		if err := a.applyGuestTools(req, intent); err != nil {
			return nil, err
		}
		if err := a.applyNetwork(ctx, req, intent); err != nil {
			return nil, err
		}
	}
	a.applyPluginIntents(req, intent)

	if len(intent.Env) == 0 {
		intent.Env = nil
	}
	ok = true
	return intent, nil
}

func (a *FyRunAdapter) isPluginActive(id string, defaultActive bool) bool {
	if a.Registry == nil {
		return defaultActive
	}
	return a.Registry.IsActive(id)
}

func (a *FyRunAdapter) guestToolsServer() (*guesttools.Server, error) {
	if a.Registry != nil {
		if raw, ok := a.Registry.LookupService(ServiceGuestToolsTransport); ok {
			if srv, ok := raw.(*guesttools.Server); ok && srv != nil {
				return srv, nil
			}
		}
	}
	if a.Callbacks.EnsureGuestTools != nil {
		srv, _, err := a.Callbacks.EnsureGuestTools()
		return srv, err
	}
	return nil, nil
}

func (a *FyRunAdapter) applyGuestTools(req FyRunLaunchRequest, intent *FyRunLaunchIntent) error {
	if !a.isPluginActive(IDGuestTools, true) {
		return nil
	}
	if a.Callbacks.LoadAndRegisterGuestTools == nil {
		return nil
	}
	srv, err := a.guestToolsServer()
	if err != nil {
		return fmt.Errorf("ensure Guest Tools server: %w", err)
	}
	if srv == nil {
		return nil
	}
	gtCfg, err := a.Callbacks.LoadAndRegisterGuestTools(srv, srv.Port(), req.VMDir, req.VMName)
	if err != nil || !gtCfg.IntegrationAllowed() || gtCfg.Token == "" || !srv.HasVM(req.VMName) {
		if errors.Is(err, guesttools.ErrEndpointChanged) {
			intent.Warnings = append(intent.Warnings, err.Error())
		}
		return nil
	}
	regGen := srv.RegistrationGen(req.VMName)
	vmName := req.VMName
	intent.OnCleanup(func() {
		srv.StopManagementNetwork(vmName)
		if regGen > 0 {
			srv.UnregisterVMIfGen(vmName, regGen)
		} else {
			srv.UnregisterVM(vmName)
		}
	})
	// FyRun reaches the host Guest Tools HTTP/WebDAV/Clipboard server over the
	// 10.0.2.2 gateway port directly; no QEMU management socket relay is used.
	srv.StopManagementNetwork(req.VMName)

	port := srv.Port()
	if port > 0 {
		intent.GatewayHostPort = port
		intent.GuestToolsEnabled = true
		populateGuestToolsEnv(intent.Env, srv, gtCfg, req.VMName, port, req.RuntimeCaps, a.isPluginActive(IDInput, true))
	}

	wantMedia := req.AttachGuestTools || reims.HasGuestToolsArgs(req.ExtraArgs)
	if wantMedia && a.Callbacks.GuestToolsImg != nil && port > 0 {
		imgPath := strings.TrimSpace(a.Callbacks.GuestToolsImg(req.VMName))
		if imgPath != "" {
			if _, statErr := os.Stat(imgPath); errors.Is(statErr, os.ErrNotExist) && a.Callbacks.BuildGuestToolsImage != nil {
				if buildErr := a.Callbacks.BuildGuestToolsImage(req.VMName, req.VMDir); buildErr != nil {
					return fmt.Errorf("build Guest Tools image: %w", buildErr)
				}
			}
			mount := FyRunMediaMount{
				Path:     imgPath,
				ReadOnly: true,
				Label:    guesttools.ToolsVolumeName,
			}
			if err := mount.Validate(); err != nil {
				return err
			}
			intent.ExtraNVMe = append(intent.ExtraNVMe, mount)
		}
	}
	return nil
}

func (a *FyRunAdapter) applyNetwork(ctx context.Context, req FyRunLaunchRequest, intent *FyRunLaunchIntent) error {
	rec, recErr := reims.ReadNetworkRecord(req.VMDir)
	netEnabled := false
	if req.NetworkEnabled != nil {
		netEnabled = *req.NetworkEnabled
	} else {
		netEnabled, _ = reims.ReadVMNetworkEnabled(req.VMDir)
	}
	mode := reims.EffectiveNetworkMode(netEnabled, req.ExtraArgs, rec)

	bridgeEligible := recErr == nil && !rec.Corrupt && !rec.Pending && mode == FyRunNetModeBridge && rec.UplinkGUID != ""
	if bridgeEligible && a.isPluginActive(IDNpcapBridge, true) {
		mac, err := resolveFyRunMAC(req.MACAddress, req.VMDir, true)
		if err != nil {
			return err
		}
		sockPath := resolveBridgeSocketPath(req.VMDir, req.VMName, rec, a.Callbacks.GetConfig)
		if a.Callbacks.PrepareVMNetwork != nil {
			releaseNet, err := a.Callbacks.PrepareVMNetwork(ctx, req.VMName, false)
			if err != nil {
				return err
			}
			if releaseNet != nil {
				intent.OnCleanup(releaseNet)
			}
		}
		intent.NetworkMode = FyRunNetModeBridge
		intent.BridgeSwitchEndpoint = sockPath
		intent.MACAddress = mac
	} else {
		if bridgeEligible && !a.isPluginActive(IDNpcapBridge, true) {
			intent.Warnings = append(intent.Warnings, "Npcap bridge plugin is disabled; bridge switch endpoint skipped")
		}
		if netEnabled {
			intent.NetworkMode = FyRunNetModeNAT
			mac, err := resolveFyRunMAC(req.MACAddress, req.VMDir, false)
			if err != nil {
				return err
			}
			intent.MACAddress = mac
		} else {
			intent.NetworkMode = FyRunNetModeOff
		}
	}

	if req.SSHPort != 0 {
		if intent.NetworkMode == FyRunNetModeOff {
			return errors.New("SSH port forwarding requires networking enabled")
		}
		fwd := FyRunPortForward{
			HostAddress: "127.0.0.1",
			HostPort:    req.SSHPort,
			GuestPort:   22,
			Protocol:    "tcp",
			Purpose:     "ssh",
		}
		if err := fwd.Validate(); err != nil {
			return err
		}
		intent.PortForwards = append(intent.PortForwards, fwd)
	}
	return nil
}

func (a *FyRunAdapter) applyDisplay(req FyRunLaunchRequest, intent *FyRunLaunchIntent) error {
	if strings.ContainsAny(req.WindowTitle, "\x00\r\n") {
		return errors.New("window title must not contain control characters")
	}
	if !req.Headless {
		title := strings.TrimSpace(req.WindowTitle)
		if title == "" {
			title = strings.TrimSpace(req.VMName)
		}
		intent.WindowTitle = title
	}

	rawRes := strings.TrimSpace(req.DisplayResolution)
	if rawRes == "" && req.VMDir != "" {
		if doc, err := reims.ReadVMToml(req.VMDir); err == nil {
			if cfgRes, ok := doc.DisplayResolution(); ok {
				rawRes = strings.TrimSpace(cfgRes)
			}
		}
	}
	if rawRes != "" {
		norm, err := normalizeFyRunDisplayResolution(rawRes)
		if err != nil {
			return err
		}
		intent.DisplayResolution = norm
	}
	return nil
}

func (a *FyRunAdapter) applyPluginIntents(req FyRunLaunchRequest, intent *FyRunLaunchIntent) {
	seenFwd := make(map[string]bool, len(intent.PortForwards))
	for _, existing := range intent.PortForwards {
		seenFwd[portForwardKey(existing)] = true
	}
	for _, in := range req.Intents {
		intent.Warnings = append(intent.Warnings, in.Warnings...)
		for _, pf := range in.PortForwards {
			if err := pf.Validate(); err != nil {
				intent.Warnings = append(intent.Warnings, fmt.Sprintf("plugin %s: %v", in.PluginID, err))
				continue
			}
			if intent.NetworkMode == FyRunNetModeOff {
				intent.Warnings = append(intent.Warnings, fmt.Sprintf("plugin %s: port forward %d->%d skipped because networking is disabled", in.PluginID, pf.HostPort, pf.GuestPort))
				continue
			}
			proto := pf.Protocol
			if proto == "" {
				proto = "tcp"
			}
			hostAddr := pf.HostAddress
			if hostAddr == "" {
				hostAddr = "127.0.0.1"
			}
			fyFwd := FyRunPortForward{
				HostAddress: hostAddr,
				HostPort:    pf.HostPort,
				GuestPort:   pf.GuestPort,
				Protocol:    proto,
				Purpose:     in.PluginID,
			}
			key := portForwardKey(fyFwd)
			if seenFwd[key] {
				continue
			}
			seenFwd[key] = true
			intent.PortForwards = append(intent.PortForwards, fyFwd)
		}
		for k, v := range in.Env {
			if !plugin.ValidateEnvKey(in.PluginID, k) {
				intent.Warnings = append(intent.Warnings, fmt.Sprintf("plugin %s env %q rejected (outside namespace/allowlist)", in.PluginID, k))
				continue
			}
			intent.Env[k] = v
		}
	}
}

func populateGuestToolsEnv(
	env map[string]string,
	srv *guesttools.Server,
	gtCfg guesttools.VMConfig,
	vmName string,
	port int,
	caps []string,
	inputActive bool,
) {
	if plugin.HasCap(caps, "window-file-drop") {
		if token := srv.HostDropToken(gtCfg.DriverID, vmName); token != "" {
			env["REIMS_GO_DROP_URL"] = fmt.Sprintf("http://127.0.0.1:%d/v1/host-drop", port)
			env["REIMS_GO_DROP_TOKEN"] = token
		}
	}
	if inputActive && plugin.HasCap(caps, "win32-unicode-input") {
		env["REIMS_GO_INPUT_URL"] = fmt.Sprintf("http://127.0.0.1:%d/v1/host-text", port)
		env["REIMS_GO_INPUT_TOKEN"] = gtCfg.Token
	}
}

func resolveBridgeSocketPath(vmDir, vmName string, rec reims.NetworkRecord, getConfig func() config.Config) string {
	tmpDir := ""
	if getConfig != nil {
		cfg := getConfig()
		tmpDir = cfg.TempDir()
	}
	sockPath := rec.SocketPath
	if sockPath == "" || !privsock.Suitable(filepath.Dir(sockPath)) {
		sockPath = privsock.VMSocketPath(vmDir, tmpDir, vmName, "bridge.sock")
	}
	return sockPath
}

func resolveFyRunMAC(explicit, vmDir string, required bool) (string, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" && vmDir != "" {
		if fromToml, err := reims.ReadVMNetworkMAC(vmDir); err == nil {
			return fromToml, nil
		} else if required {
			return "", err
		}
		return "", nil
	}
	if raw == "" {
		if required {
			return "", errors.New("bridge networking requires a valid MAC address")
		}
		return "", nil
	}
	hw, err := net.ParseMAC(raw)
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || (hw[0]|hw[1]|hw[2]|hw[3]|hw[4]|hw[5]) == 0 {
		return "", fmt.Errorf("invalid MAC address %q (expected nonzero unicast xx:xx:xx:xx:xx:xx)", explicit)
	}
	return strings.ToLower(hw.String()), nil
}

func normalizeFyRunDisplayResolution(resolution string) (string, error) {
	raw := strings.TrimSpace(resolution)
	head, _, _ := strings.Cut(raw, "@")
	head, _, _ = strings.Cut(strings.TrimSpace(head), " ")
	wStr, hStr, ok := strings.Cut(strings.ToLower(head), "x")
	if !ok {
		return "", fmt.Errorf("invalid display resolution %q (expected WIDTHxHEIGHT)", resolution)
	}
	w, err := parseBoundedInt(wStr, 640, 65535)
	if err != nil {
		return "", fmt.Errorf("display resolution %q width: %w", resolution, err)
	}
	h, err := parseBoundedInt(hStr, 480, 65535)
	if err != nil {
		return "", fmt.Errorf("display resolution %q height: %w", resolution, err)
	}
	return strconv.Itoa(w) + "x" + strconv.Itoa(h), nil
}

func parseBoundedInt(raw string, lo, hi int) (int, error) {
	v, err := strconv.Atoi(raw)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("must be within %d..%d", lo, hi)
	}
	return v, nil
}

func portForwardKey(p FyRunPortForward) string {
	proto := p.Protocol
	if proto == "" {
		proto = "tcp"
	}
	addr := p.HostAddress
	if addr == "" {
		addr = "127.0.0.1"
	}
	return fmt.Sprintf("%s:%s:%d:%d", proto, addr, p.HostPort, p.GuestPort)
}
