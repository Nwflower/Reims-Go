package reims

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Client wraps reims-ctl invocations using an isolated portable runtime.
type Client struct {
	Binary           string
	Env              []string
	Locale           i18n.Locale
	DisplayFixedMode bool
	WindowAspectLock bool

	media       *installer.Client
	imagesDir   string
	tempDir     string
	qemuPath    string
	qemuImgPath string
	registryDir string
	probeGPUs   func() []host.GPUInfo
	statFile    func(string) (os.FileInfo, error)
	checkLaunch func(context.Context, io.Writer) error

	listPhysicalDisks func() ([]host.RawDiskCandidate, error)
}

func NewClient(cfg *config.Config, installed rt.Installed) *Client {
	c := &Client{
		Binary:           installed.ReimsCtlPath(),
		qemuPath:         installed.QemuPath(),
		qemuImgPath:      installed.QemuImgPath(),
		Env:              rt.BuildChildEnv(cfg, installed),
		DisplayFixedMode: installed.Manifest.HasCapability("display-fixed-mode"),
		WindowAspectLock: installed.Manifest.HasCapability(rt.WindowAspectLockCapability),
	}
	if cfg != nil {
		c.Locale = cfg.Locale
		if cfg.DataRoot != "" {
			selection := *cfg
			if host.Platform().RawDisk && installed.Manifest.HasCapability("win32-native-aio") {
				c.listPhysicalDisks = func() ([]host.RawDiskCandidate, error) {
					return host.ListPhysicalInstallDisks(selection.DataRoot)
				}
			}
			c.checkLaunch = func(ctx context.Context, warnings io.Writer) error {
				return rt.CheckLaunch(ctx, selection, installed, warnings)
			}
			c.media = installer.NewClient(cfg)
			c.imagesDir = cfg.ImagesDir()
			c.tempDir = cfg.TempDir()
			c.registryDir = registry.Dir(cfg.DataRoot)
		}
	}
	return c
}

// IsWindowsRawDevicePath reports whether path targets a Windows raw disk,
// partition, or volume device path.
func IsWindowsRawDevicePath(path string) bool {
	return host.IsWindowsRawDevicePath(path)
}

// DiskPath resolves the system disk path returned by reims-ctl show.
func (d VMDetail) DiskPath() string {
	raw := strings.TrimSpace(d.Disk)
	if idx := strings.LastIndex(raw, " ("); idx > 0 && strings.HasSuffix(raw, ")") {
		raw = strings.TrimSpace(raw[:idx])
	}
	if IsWindowsRawDevicePath(raw) {
		return raw
	}
	raw = config.ExpandHomePath(raw)
	if filepath.IsAbs(raw) {
		return raw
	}
	if d.Directory == "" {
		return ""
	}
	if raw == "" {
		raw = "disk.qcow2"
	}
	return filepath.Join(d.Directory, raw)
}

type VMListItem = driver.VMListItem

type VMDetail struct {
	Name                   string `json:"name"`
	State                  string `json:"state"`
	Headless               bool   `json:"headless,omitempty"`
	Kind                   string `json:"kind"`
	Directory              string `json:"directory"`
	QMPSocket              string `json:"-"`
	CPUs                   int    `json:"cpus"`
	Memory                 string `json:"memory"`
	Disk                   string `json:"disk"`
	DiskController         string `json:"disk_controller"`
	DiskCache              string `json:"disk_cache"`
	Graphics               string `json:"graphics"`
	Display                string `json:"display"`
	Displays               int    `json:"displays"`
	Resolution             string `json:"resolution"`
	AutoResolution         bool   `json:"auto_resolution"`
	LockAspectRatio        bool   `json:"lock_aspect_ratio"`
	NativeWindowAspectLock bool   `json:"native_window_aspect_lock,omitempty"`
	GPU                    string `json:"gpu"`
	HasOpenCore            bool   `json:"has_opencore"`
	HasInstaller           bool   `json:"has_installer"`
	RecoveryMode           bool   `json:"recovery_mode"`
	InstallerPath          string `json:"installer_path,omitempty"`
	CPUModel               string `json:"cpu_model"`
	Audio                  bool   `json:"audio"`
	AudioBackend           string `json:"audio_backend,omitempty"`
	AudioRaw               string `json:"audio_raw"`
	Trackpad               bool   `json:"trackpad,omitempty"`
	Wireless               bool   `json:"wireless,omitempty"`
	Network                bool   `json:"network"`
	NetworkSummary         string `json:"network_summary"`
	NetworkMode            string `json:"network_mode"`
	SSHPort                int    `json:"ssh_port"`
	Logs                   bool   `json:"logs"`
	LogLevel               string `json:"log_level"`
	StopTimeout            int    `json:"stop_timeout"`
	Capture                bool   `json:"capture"`
	CaptureSupported       bool   `json:"capture_supported"`
	Borderless             bool   `json:"borderless"`
	ExtraArgs              string `json:"extra_args"`
	GuestToolsAttached     bool   `json:"guest_tools_attached"`
	GuestToolsConfigured   bool   `json:"guest_tools_configured"`
	GuestToolsConnected    bool   `json:"guest_tools_connected"`
	GuestToolsMountMode    string `json:"guest_tools_mount_mode,omitempty"`
	GuestToolsPreventSleep bool   `json:"guest_tools_prevent_sleep"`
	GuestToolsSleepActive  bool   `json:"guest_tools_sleep_active"`
	GuestToolsAgentVersion int    `json:"guest_tools_agent_version,omitempty"`
	// GuestToolsDropAccessDenied reflects the guest's live Network Volumes permission status.
	GuestToolsDropAccessDenied bool `json:"guest_tools_drop_access_denied"`
	// GuestToolsDisabled is set when the Guest Tools plugin is switched off.
	GuestToolsDisabled bool   `json:"guest_tools_disabled,omitempty"`
	SharedDir          string `json:"shared_dir,omitempty"`
	GuestLang          string `json:"guest_lang,omitempty"`
	// NestedVirt is the VM's nested-virtualization switch (vmstart.ReadVMNestedVirt).
	NestedVirt        bool         `json:"nested_virt"`
	NestedVirtInvalid bool         `json:"nested_virt_invalid,omitempty"`
	SuspendInfo       *SuspendInfo `json:"suspend_info,omitempty"`
}

type ValidationIssue struct {
	Field   string         `json:"field"`
	Code    string         `json:"code,omitempty"`
	Params  map[string]any `json:"params,omitempty"`
	Message string         `json:"message"`
}

type CreateOpts struct {
	Name       string `json:"name"`
	Dir        string `json:"dir,omitempty"`
	SourceMode string `json:"source_mode,omitempty"` // "apple" | "installer" | "disk"
	MacOS      string `json:"macos,omitempty"`
	// Offline makes --macos an offline installer of one release (13 to 20 GB)
	// that installs with no network; upstream advises the VM's network off then
	// (`reims-ctl create --help`, 3731afd). Network defaults to false with it.
	Offline        bool   `json:"offline,omitempty"`
	Installer      string `json:"installer,omitempty"`
	CPUs           int    `json:"cpus,omitempty"`
	Memory         string `json:"memory,omitempty"`
	DiskSize       string `json:"disk_size,omitempty"`
	Disk           string `json:"disk,omitempty"`
	DiskMode       string `json:"disk_mode,omitempty"`
	PhysicalDiskID string `json:"physical_disk_id,omitempty"`
	DiskController string `json:"disk_controller,omitempty"`
	DiskCache      string `json:"disk_cache,omitempty"`
	Graphics       string `json:"graphics,omitempty"`
	GPU            string `json:"gpu,omitempty"`
	Resolution     string `json:"resolution,omitempty"`
	AutoResolution *bool  `json:"auto_resolution,omitempty"`
	Displays       int    `json:"displays,omitempty"`
	Borderless     *bool  `json:"borderless,omitempty"`
	Capture        *bool  `json:"capture,omitempty"`
	Audio          *bool  `json:"audio,omitempty"`
	Network        *bool  `json:"network,omitempty"`
	NetworkMode    string `json:"network_mode,omitempty"`
	UplinkGUID     string `json:"uplink_guid,omitempty"`
	SSHPort        int    `json:"ssh_port,omitempty"`
	Logs           *bool  `json:"logs,omitempty"`
	GuestLang      string `json:"guest_lang,omitempty"`
	Start          bool   `json:"start,omitempty"`
}

type SetOpts struct {
	Name            string   `json:"name"`
	CPUs            int      `json:"cpus,omitempty"`
	Memory          string   `json:"memory,omitempty"`
	Graphics        string   `json:"graphics,omitempty"`
	Displays        int      `json:"displays,omitempty"`
	DiskController  string   `json:"disk_controller,omitempty"`
	DiskCache       string   `json:"disk_cache,omitempty"`
	Resolution      string   `json:"resolution,omitempty"`
	AutoResolution  *bool    `json:"auto_resolution,omitempty"`
	LockAspectRatio *bool    `json:"lock_aspect_ratio,omitempty"`
	Borderless      *bool    `json:"borderless,omitempty"`
	Capture         *bool    `json:"capture,omitempty"`
	GPU             string   `json:"gpu,omitempty"`
	Logs            *bool    `json:"logs,omitempty"`
	LogLevel        string   `json:"log_level,omitempty"`
	Audio           *bool    `json:"audio,omitempty"`
	AudioBackend    string   `json:"audio_backend,omitempty"`
	Trackpad        *bool    `json:"trackpad,omitempty"`
	Wireless        *bool    `json:"wireless,omitempty"`
	Network         *bool    `json:"network,omitempty"`
	SSHPort         *int     `json:"ssh_port,omitempty"`
	StopTimeout     *int     `json:"stop_timeout,omitempty"`
	ExtraArgs       *string  `json:"extra_args,omitempty"`
	Env             []string `json:"env,omitempty"`
	GuestLang       string   `json:"guest_lang,omitempty"`
	// NestedVirt is Reims-Go's own switch (vmstart.SaveVMNestedVirt), not a reims-ctl option.
	NestedVirt *bool `json:"nested_virt,omitempty"`
}

var (
	reVMName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	reSizeG  = regexp.MustCompile(`(?i)^(\d+)\s*([GM])$`)
	reRes    = regexp.MustCompile(`^(\d{3,5})x(\d{3,5})$`)
	// reResIn finds a WIDTHxHEIGHT inside `show`'s display line (reRes is a
	// whole-value check and never matched there).
	reResIn = regexp.MustCompile(`\b\d{3,5}x\d{3,5}\b`)
	reMac   = regexp.MustCompile(`(?i),?\s*mac\s+[0-9a-f]{2}(:[0-9a-f]{2}){5}`)
)

func (c *Client) run(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	return c.runWithEnv(ctx, "", stdout, stderr, args...)
}

func (c *Client) runWithEnv(ctx context.Context, env string, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, c.Binary, args...)
	host.HideConsole(cmd)
	cmd.Env = c.Env
	if env != "" {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(slices.Clip(cmd.Env), env)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	return cmd.Run()
}

func (c *Client) List(ctx context.Context) ([]VMListItem, error) {
	var list []VMListItem
	err := c.inventory(ctx, &list)
	return list, err
}

func (c *Client) ListRaw(ctx context.Context) ([]map[string]any, error) {
	var list []map[string]any
	err := c.inventory(ctx, &list)
	return list, err
}

func (c *Client) inventory(ctx context.Context, dst any) error {
	c.recoverForInspection("")
	if items, ok := registry.StoppedInventory(ctx, c.registryDir, readVMMetadata); ok {
		if list, typed := dst.(*[]VMListItem); typed {
			*list = items
			return nil
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, dst)
	}
	var out, errBuf bytes.Buffer
	if err := c.runWithEnv(ctx, "REIMS_CTL_INSPECT_ONLY=1", &out, &errBuf, "list", "--json"); err != nil {
		return fmt.Errorf("reims-ctl list: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	return json.Unmarshal(out.Bytes(), dst)
}

func (c *Client) Show(ctx context.Context, name string) (VMDetail, error) {
	c.recoverForInspection(name)
	d, err := c.InspectVM(ctx, name)
	if err != nil {
		return VMDetail{}, err
	}
	d.CaptureSupported = c.AllowsSetCapture()
	applyBorderlessResolutionFallback(&d)
	return d, nil
}

// InspectVM only runs read-only show, without recovery or feature probes.
func (c *Client) InspectVM(ctx context.Context, name string) (VMDetail, error) {
	var out, errBuf bytes.Buffer
	if err := c.runWithEnv(ctx, "REIMS_CTL_INSPECT_ONLY=1", &out, &errBuf, "show", name); err != nil {
		return VMDetail{}, fmt.Errorf("reims-ctl show %s: %w (%s)", name, err, strings.TrimSpace(errBuf.String()))
	}
	return ParseShow(name, out.String()), nil
}

func (c *Client) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.registryDir != "" {
		vms, err := readRegisteredVMs(c.registryDir)
		if err != nil {
			return "", err
		}
		if vm := findRegisteredVM(vms, name); vm.Directory != "" {
			text, err := registry.ReadLog(vm.Directory, serial)
			if !os.IsNotExist(err) {
				return text, err
			}
		}
	}
	args := []string{"logs", name}
	if serial {
		args = append(args, "--serial")
	}
	var out, errBuf bytes.Buffer
	if err := c.run(ctx, &out, &errBuf, args...); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s", msg)
	}
	return out.String(), nil
}

func (c *Client) Create(ctx context.Context, o CreateOpts, stdout, stderr io.Writer) error {
	physical := o.PhysicalDiskID != "" || host.IsWindowsWholeDiskPath(o.Disk)
	if physical {
		mode := strings.ToLower(strings.TrimSpace(o.DiskMode))
		if mode != "" && mode != "in-place" && mode != "inplace" {
			return fmt.Errorf("%s", i18n.T(c.Locale, "validate.raw_disk_in_place_only"))
		}
		if c.imagesDir == "" || o.Start {
			return c.physicalDiskError()
		}
	}
	// Keep Offline for network defaults, but hand the runtime a concrete
	// installer so it cannot start another catalog lookup or transfer.
	if o.MacOS != "" && o.Installer == "" && c.media != nil && o.SourceMode != "disk" && (o.Disk == "" || physical) {
		image, err := c.media.Prepare(ctx, o.MacOS, o.Offline || o.SourceMode == "offline", stderr)
		if err != nil {
			return err
		}
		o.Installer = image
	}
	if o.Installer != "" {
		o.MacOS = ""
	}
	args, err := BuildCreateArgs(o)
	if err != nil {
		return err
	}
	if c.imagesDir == "" || o.Disk == "" {
		return c.run(ctx, stdout, stderr, args...)
	}
	return c.createWithDisk(ctx, o, physical, args, stdout, stderr)
}

func (c *Client) Set(ctx context.Context, o SetOpts, stdout, stderr io.Writer) error {
	skipCapture := o.Capture != nil && !c.AllowsSetCapture()
	if skipCapture {
		o.Capture = nil
	}
	args, err := BuildSetArgs(o)
	if err != nil {
		return err
	}
	if skipCapture && len(args) == 2 {
		return nil
	}
	return c.run(ctx, stdout, stderr, args...)
}

type IncomingSupport struct {
	OneShot bool
	Checked bool
}

// SupportsIncoming probes the selected runtime each time. Only a successful
// help response can establish that the legacy launch is needed.
func (c *Client) SupportsIncoming(ctx context.Context, needExtraArgs bool) (IncomingSupport, error) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	err := c.runWithEnv(probe, "NO_COLOR=1", &out, &out, "start", "--help")
	if probe.Err() != nil {
		return IncomingSupport{}, probe.Err()
	}
	if err != nil {
		return IncomingSupport{}, fmt.Errorf("reims-ctl start --help: %w (%s)", err, strings.TrimSpace(out.String()))
	}
	return parseStartHelp(out.String(), needExtraArgs), nil
}

var (
	ansiCSI           = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	optionsHeading    = regexp.MustCompile(`(?m)^Options:[ \t\r]*$`)
	optionDeclaration = regexp.MustCompile(`^([ \t]*)(?:(-[a-zA-Z0-9])(?:,[ \t]*(--[a-zA-Z0-9-]+))?|(--[a-zA-Z0-9-]+))(?:[= \t]|$)`)
)

func parseStartHelp(help string, needExtraArgs bool) IncomingSupport {
	help = ansiCSI.ReplaceAllString(help, "")
	heading := optionsHeading.FindStringIndex(help)
	if heading != nil {
		help = help[heading[1]:]
	}
	shortCol, longCol := -1, -1
	var incoming, extraArgs, digest, dir, receipt bool
	for line := range strings.SplitSeq(help, "\n") {
		line = strings.TrimRight(line, "\r \t")
		if line == "" {
			continue
		}
		if strings.HasSuffix(strings.TrimSpace(line), ":") && !strings.HasPrefix(strings.TrimSpace(line), "-") {
			break
		}
		if line[0] != ' ' && line[0] != '\t' && line[0] != '-' {
			if heading != nil || longCol >= 0 || line == "Examples:" {
				break
			}
			continue
		}
		fields := optionDeclaration.FindStringSubmatch(line)
		if fields == nil {
			continue
		}
		col := len(fields[1])
		if longCol >= 0 && col > longCol {
			continue // Wrapped descriptions sometimes start with an option name.
		}
		option := fields[4]
		if fields[2] != "" {
			if shortCol >= 0 && col > shortCol {
				continue
			}
			shortCol = col
			// clap reserves "-x, " before aligned long-only declarations.
			option = fields[3]
			longCol = max(longCol, col+4, strings.Index(line, option))
		} else if longCol < 0 {
			longCol = col
		}
		if option == "" {
			continue
		}
		tail := line[strings.Index(line, option)+len(option):]
		switch option {
		case "--incoming":
			incoming = incoming || tail == "" || strings.HasPrefix(tail, "  ") || strings.HasPrefix(tail, "\t")
		case "--extra-args":
			extraArgs = extraArgs || strings.HasPrefix(tail, " <ARGS>") || strings.HasPrefix(tail, "=<ARGS>")
		case "--expected-config-sha256":
			digest = true
		case "--expected-vm-dir":
			dir = true
		case "--incoming-json":
			receipt = true
		}
	}
	oneShot := incoming && (!needExtraArgs || extraArgs)
	return IncomingSupport{OneShot: oneShot, Checked: oneShot && digest && dir && receipt}
}

// StartOpts configures a single `reims-ctl start` invocation.
type StartOpts struct {
	Headless bool
}

func (c *Client) Start(ctx context.Context, name string, stdout, stderr io.Writer) error {
	return c.StartWithOptions(ctx, name, StartOpts{}, stdout, stderr)
}

func (c *Client) StartWithOptions(ctx context.Context, name string, opts StartOpts, stdout, stderr io.Writer) error {
	if opts.Headless && !c.SupportsStartHeadless() {
		return i18n.NewCodedError(c.Locale, "E_HEADLESS_UNSUPPORTED_RUNTIME", "err.headless.unsupported_runtime", nil, nil)
	}
	release, err := c.LockLaunch(ctx, name, stderr)
	if err != nil {
		return err
	}
	defer release()
	args := []string{"start"}
	if opts.Headless {
		args = append(args, "--headless")
	}
	args = append(args, name)
	return c.run(ctx, stdout, stderr, args...)
}

// LockLaunch completes the blocking preflight before the final snapshot validation.
func (c *Client) LockLaunch(ctx context.Context, name string, stderr io.Writer) (func(), error) {
	if c.checkLaunch != nil {
		if err := c.checkLaunch(ctx, stderr); err != nil {
			return nil, err
		}
	}
	return c.LockDiskForWrite(ctx, name, "")
}

func (c *Client) Stop(ctx context.Context, name string, stdout, stderr io.Writer, flags ...string) error {
	args := append([]string{"stop"}, flags...)
	return c.run(ctx, stdout, stderr, append(args, name)...)
}

func (c *Client) StopForce(ctx context.Context, name string, stdout, stderr io.Writer) error {
	return c.Stop(ctx, name, stdout, stderr, "--force")
}

func (c *Client) Eject(ctx context.Context, name string, stdout, stderr io.Writer) error {
	return c.run(ctx, stdout, stderr, "eject", name)
}

// Insert attaches an installer or recovery image for the VM's next start
// (`reims-ctl insert NAME PATH`, upstream 3731afd cli.rs:95, 694-701).
func (c *Client) Insert(ctx context.Context, name, path string, stdout, stderr io.Writer) error {
	return c.run(ctx, stdout, stderr, "insert", name, path)
}

func (c *Client) UpdateOpenCore(ctx context.Context, name string, bootSelection bool, stdout, stderr io.Writer) error {
	return c.run(ctx, stdout, stderr, BuildUpdateOpenCoreArgs(name, bootSelection)...)
}

func (c *Client) Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error {
	removeVM := func() error {
		return c.run(ctx, stdout, stderr, BuildDeleteArgs(name, keepFiles)...)
	}
	return c.deleteWithCoW(ctx, name, keepFiles, stdout, removeVM)
}

// IsRunning reports whether the VM runs, either in d or in a fresh list.
func (c *Client) IsRunning(ctx context.Context, d VMDetail) bool {
	if d.State == "running" {
		return true
	}
	list, err := c.List(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(vm VMListItem) bool { return vm.Name == d.Name && vm.State == "running" })
}
