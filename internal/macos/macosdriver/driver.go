package macosdriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// ReimsMacOSCapabilities lists all capabilities supported by builtin.driver.reims-macos.
var ReimsMacOSCapabilities = []string{
	driver.CapCreatePlan,
	driver.CapSnapshot,
	driver.CapCowClone,
	driver.CapResize,
	driver.CapQMP,
	driver.CapSSH,
	driver.CapGuestTools,
	driver.CapAffinity,
	driver.CapOpenCore,
	driver.CapRecovery,
}

// ReimsMacOSDriver adapts internal/macos/reims into the generic driver.Driver interface
// as the compiled-in `builtin.driver.reims-macos` extension (§3.2, §5.3).
type Options struct {
	LegacyRuntime          bool // Explicit legacy protocol selection for compatibility fixtures.
	FyRunAdapter           *builtin.FyRunAdapter
	OwnerID                string
	ManagedByDesktop       bool
	WHPXFallbackEnabled    func() bool
	ColdRebootEnabled      func() bool
	MigrateLedger          func(*plugin.ArgLedger)
	PrepareGuestToolsImage func(string, string) error
	PrepareNetwork         func(context.Context, string, bool) (func(), error)
}

type ReimsMacOSDriver struct {
	fyRun      bool
	getConfig  func() config.Config
	opts       Options
	phaseMu    sync.Mutex
	phaseCache map[string]cachedMacOSPhase
}

var _ driver.Driver = (*ReimsMacOSDriver)(nil)

// NewReimsMacOSDriver creates the built-in macOS driver adapter.
func NewReimsMacOSDriver(getConfig func() config.Config, options ...Options) *ReimsMacOSDriver {
	var opts Options
	if len(options) > 0 {
		opts = options[0]
	}
	return &ReimsMacOSDriver{getConfig: getConfig, opts: opts, fyRun: useFyRunMacOS() && !opts.LegacyRuntime}
}

func (d *ReimsMacOSDriver) ID() string { return driver.BuiltinReimsMacOSDriverID }

func (d *ReimsMacOSDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "macOS (Reims vGPU)", EnUS: "macOS (Reims vGPU)"}
}

func useFyRunMacOS() bool { return runtime.GOOS == "windows" && runtime.GOARCH == "amd64" }

func (d *ReimsMacOSDriver) RuntimeKind() string {
	if d.fyRun {
		return rt.FyRunKind
	}
	return rt.DefaultKind
}

func (d *ReimsMacOSDriver) fyRuntime() (rt.Installed, error) {
	cfg := d.getConfig()
	active, err := rt.ResolveForKind(&cfg, rt.FyRunKind)
	if err != nil {
		return rt.Installed{}, fmt.Errorf("install the FyRun macOS runtime: %w", err)
	}
	if err := active.CheckFyRunMacOS(); err != nil {
		return rt.Installed{}, err
	}
	return *active, nil
}

func (d *ReimsMacOSDriver) store() registry.Store {
	return registry.Store{Dir: registry.Dir(d.getConfig().DataRoot)}
}

func (d *ReimsMacOSDriver) vmDir(name string) (string, error) {
	entries, err := d.store().ListRegistered()
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Name == name && filepath.IsAbs(e.Dir) {
			return e.Dir, nil
		}
	}
	return "", fmt.Errorf("VM %q: %w", name, os.ErrNotExist)
}
func (d *ReimsMacOSDriver) RuntimeAPIRange() string { return "^1.0.0" }
func (d *ReimsMacOSDriver) Capabilities() []string {
	return append([]string(nil), ReimsMacOSCapabilities...)
}

func (d *ReimsMacOSDriver) CreateSchema() *plugin.SettingsSchema {
	return &plugin.SettingsSchema{
		Scope: "vm",
		Properties: map[string]plugin.SettingProperty{
			"cpus":          {Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "vCPU Count"}, Default: 8},
			"memory":        {Type: "string", Title: plugin.LocalizedText{ZhCN: "内存大小", EnUS: "Memory"}, Default: "16G"},
			"disk_size":     {Type: "string", Title: plugin.LocalizedText{ZhCN: "磁盘容量", EnUS: "Disk Size"}, Default: "128G"},
			"disk_cache":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "磁盘缓存模式", EnUS: "Disk Cache"}, Default: "default", Enum: []string{"default", "writeback", "none", "unsafe"}},
			"gpu":           {Type: "string", Title: plugin.LocalizedText{ZhCN: "图形设备", EnUS: "GPU"}, Default: "auto"},
			"guest_lang":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "系统语言", EnUS: "Guest Language"}},
			"audio_backend": {Type: "string", Title: plugin.LocalizedText{ZhCN: "音频后端", EnUS: "Audio Backend"}, Default: "auto", Enum: []string{"auto", "dsound", "none", "wav"}},
		},
	}
}

func (d *ReimsMacOSDriver) SettingsSchema() *plugin.SettingsSchema {
	return &plugin.SettingsSchema{
		Scope: "vm",
		Properties: map[string]plugin.SettingProperty{
			"cpus":          {Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "vCPU Count"}},
			"memory":        {Type: "string", Title: plugin.LocalizedText{ZhCN: "内存大小", EnUS: "Memory"}},
			"disk_cache":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "磁盘缓存模式", EnUS: "Disk Cache"}, Enum: []string{"default", "writeback", "none", "unsafe"}},
			"gpu":           {Type: "string", Title: plugin.LocalizedText{ZhCN: "图形设备", EnUS: "GPU"}},
			"resolution":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "分辨率", EnUS: "Resolution"}},
			"audio_backend": {Type: "string", Title: plugin.LocalizedText{ZhCN: "音频后端", EnUS: "Audio Backend"}, Enum: []string{"auto", "dsound", "none", "wav"}},
			"guest_lang":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "系统语言", EnUS: "Guest Language"}},
			"nested_virt":   {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "嵌套虚拟化", EnUS: "Nested Virtualization"}},
		},
	}
}

func (d *ReimsMacOSDriver) client() (*reims.Client, error) {
	c, _, err := d.startClient()
	return c, err
}

func (d *ReimsMacOSDriver) prefetchPinnedAssets(ctx context.Context, cfg config.Config, active rt.Installed, assets []installer.PinnedAsset, log io.Writer) error {
	if !installer.ShouldPrefetchBootAssets(active.Manifest.UtilCommit, active.Manifest.UtilVersion) {
		return nil
	}
	if err := installer.EnsureCachedAssets(ctx, cfg.XDGCacheDir(), assets, nil, nil); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		if log != nil {
			_, _ = fmt.Fprintf(log, "Boot asset pre-fetch skipped (reims-ctl will retry): %v\n", err)
		}
	}
	return nil
}

func (d *ReimsMacOSDriver) startClient() (*reims.Client, rt.Installed, error) {
	return d.runtimeClient(false)
}

func (d *ReimsMacOSDriver) runtimeClient(inspect bool) (*reims.Client, rt.Installed, error) {
	if d.fyRun {
		return nil, rt.Installed{}, errors.New("legacy runtime client unavailable for FyRun")
	}
	cfg := d.getConfig()
	active, err := rt.ResolveForKind(&cfg, d.RuntimeKind())
	if err != nil {
		return nil, rt.Installed{}, err
	}
	if err := rt.CheckCompatibility(d.RuntimeKind(), d.RuntimeAPIRange(), *active); err != nil {
		return nil, rt.Installed{}, err
	}
	if inspect {
		// A registry-backed client recovers interrupted restores on List and
		// Show. Leave recovery to a writer while using the same ctl and env.
		return &reims.Client{Binary: active.ReimsCtlPath(), Locale: cfg.Locale,
			Env: rt.BuildChildEnvReadOnly(&cfg, *active)}, *active, nil
	}
	return reims.NewClient(&cfg, *active), *active, nil
}

func (d *ReimsMacOSDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	if d.fyRun {
		entries, err := d.store().ListRegistered()
		if err != nil {
			return nil, err
		}
		out := make([]driver.VMInfo, 0, len(entries))
		active, _ := d.fyRuntime()
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, err := d.fyInfo(e.Name, e.Dir, active)
			if errors.Is(err, os.ErrNotExist) {
				info = driver.VMInfo{Name: e.Name, Directory: e.Dir, State: "unavailable", DriverID: d.ID(), GuestOS: macOSGuestOS()}
			} else if err != nil {
				return nil, err
			}
			out = append(out, info)
		}
		return out, nil
	}
	c, active, err := d.runtimeClient(plugin.IsReadOnlyQuery(ctx))
	if err != nil {
		if errors.Is(err, rt.ErrNoActiveRuntime) {
			registered, registryErr := reims.ListRegisteredVMs(d.getConfig().DataRoot)
			if registryErr == nil && len(registered) == 0 {
				return nil, nil
			}
			return nil, errors.Join(err, registryErr)
		}
		return nil, err
	}
	items, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	caps := d.vmCapabilities(active, "", false)
	out := make([]driver.VMInfo, 0, len(items))
	var runningDirs map[string]struct{}
	for _, it := range items {
		state := it.State
		if state == "stopped" && reims.HasSuspendState(it.Dir) {
			state = "suspended"
		}
		phase := it.Phase
		if state == "running" {
			if it.Dir != "" {
				if runningDirs == nil {
					runningDirs = make(map[string]struct{})
				}
				runningDirs[it.Dir] = struct{}{}
			}
			phase = d.resolveRunningPhase(ctx, c, it)
		}
		out = append(out, driver.VMInfo{
			Name:         it.Name,
			DriverID:     d.ID(),
			Directory:    it.Dir,
			DriverName:   "macOS (Reims vGPU)",
			State:        state,
			Phase:        phase,
			Headless:     it.Headless,
			PID:          it.PID,
			Capabilities: append([]string(nil), caps...),
			GuestOS:      macOSGuestOS(),
		})
	}
	d.prunePhaseCache(runningDirs)
	return out, nil
}

func macOSGuestOS() *driver.GuestOSInfo {
	return &driver.GuestOSInfo{Family: driver.GuestFamilyMacOS, Arch: "x86_64"}
}

// PasteCombo is the key combination that pastes inside a macOS guest.
func (d *ReimsMacOSDriver) PasteCombo() string { return "meta_l+v" }

// ConsoleEndpoint selects the transport. Show supplies the per-VM address.
func (d *ReimsMacOSDriver) ConsoleEndpoint() string {
	if d.fyRun {
		return "fyrun"
	}
	return "qmp"
}

// Keymap is empty: the macOS guest uses the host's default US layout mapping.
func (d *ReimsMacOSDriver) Keymap() string { return "" }

var (
	_ driver.PhaseReporter  = (*ReimsMacOSDriver)(nil)
	_ driver.DriverMetadata = (*ReimsMacOSDriver)(nil)
)

// Phase reports recovery or installer when the VM boots from them.
func (d *ReimsMacOSDriver) Phase(ctx context.Context, name string) (string, error) {
	if d.fyRun {
		info, err := d.Show(ctx, name)
		return info.Phase, err
	}
	c, err := d.client()
	if err != nil {
		return "", err
	}
	det, err := c.Show(ctx, name)
	if err != nil {
		return "", err
	}
	return macOSPhase(det), nil
}

func macOSPhase(det reims.VMDetail) string {
	marker := startprep.ReadRecoveryMarker(det.Directory)
	switch {
	case det.RecoveryMode || marker == "on" || marker == "want":
		return driver.PhaseRecovery
	case det.HasInstaller:
		return driver.PhaseInstaller
	default:
		return driver.PhaseNormal
	}
}

func (d *ReimsMacOSDriver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	if d.fyRun {
		dir, err := d.vmDir(name)
		if err != nil {
			return driver.VMInfo{}, err
		}
		active, _ := d.fyRuntime()
		return d.fyInfo(name, dir, active)
	}
	c, active, err := d.startClient()
	if err != nil {
		return driver.VMInfo{}, err
	}
	det, err := c.Show(ctx, name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	enrichSuspendDetail(&det)
	return d.detailInfo(det, active)
}
func (d *ReimsMacOSDriver) detailInfo(det reims.VMDetail, active rt.Installed) (driver.VMInfo, error) {
	display := vmstart.ReadVMDisplay(det.Directory)
	det.AutoResolution = vmstart.SupportsAutoResolution(det.Graphics) && display.AutoResolution
	det.LockAspectRatio = vmstart.SupportsAspectLock(det.Graphics) && display.LockAspectRatio
	marker := startprep.ReadRecoveryMarker(det.Directory)
	det.RecoveryMode = marker == "on" || marker == "want"
	rawBytes, err := json.Marshal(det)
	if err != nil {
		return driver.VMInfo{}, fmt.Errorf("encode macOS VM detail: %w", err)
	}
	var data map[string]any
	if err := json.Unmarshal(rawBytes, &data); err != nil {
		return driver.VMInfo{}, fmt.Errorf("decode macOS VM detail: %w", err)
	}
	info := driver.VMInfo{
		Name:         det.Name,
		DriverID:     d.ID(),
		DriverName:   "macOS (Reims vGPU)",
		State:        det.State,
		Headless:     det.Headless,
		CPUs:         det.CPUs,
		Memory:       det.Memory,
		DiskSummary:  det.Disk,
		DiskPath:     det.DiskPath(),
		Directory:    det.Directory,
		Network:      det.Network,
		SSHPort:      det.SSHPort,
		Capabilities: d.vmCapabilities(active, det.Kind, reims.IsWindowsRawDevicePath(det.DiskPath())),
		DriverData:   data,
		GuestOS:      macOSGuestOS(),
		Phase:        macOSPhase(det),
	}
	if d.fyRun {
		data["console_endpoint"] = fyrun.ControlEndpoint(det.Directory)
	}
	driver.SyncSSHEndpoint(&info)
	return info, nil
}

func (d *ReimsMacOSDriver) ValidateCreate(_ context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	var opts reims.CreateOpts
	if err := decodeMap(req.Options, &opts); err != nil {
		return []driver.ValidationIssue{{Field: "options", Message: err.Error()}}
	}
	if opts.Name == "" {
		opts.Name = req.Name
	}
	if opts.Dir == "" {
		opts.Dir = req.Dir
	}
	cfg := d.getConfig()
	rep := host.Inspect(cfg.DataRoot)
	issues := reims.ValidateCreate(opts, rep, cfg.Locale)
	var registered []reims.VMListItem
	xdgDataDir := ""
	if strings.TrimSpace(cfg.DataRoot) != "" {
		xdgDataDir = cfg.XDGDataDir()
		if regVMs, err := d.store().ListRegistered(); err == nil {
			for _, vm := range regVMs {
				registered = append(registered, reims.VMListItem{Name: vm.Name, Dir: vm.Dir})
			}
		}
	}
	if issue := reims.ValidateCreateTargetDir(xdgDataDir, opts, registered, cfg.Locale); issue != nil {
		issues = append(issues, *issue)
	}
	out := make([]driver.ValidationIssue, 0, len(issues))
	for _, is := range issues {
		out = append(out, driver.ValidationIssue{Field: is.Field, Message: is.Message})
	}
	return out
}

func (d *ReimsMacOSDriver) Create(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	if d.fyRun {
		return d.createFyRun(ctx, req, stdout, stderr)
	}
	c, active, err := d.startClient()
	if err != nil {
		return err
	}
	var opts reims.CreateOpts
	if err := decodeMap(req.Options, &opts); err != nil {
		return err
	}
	loc := i18n.EffectiveLocale(d.getConfig().Locale)
	if !active.Manifest.HasCapability("win32-native-aio") {
		if dcache := strings.TrimSpace(opts.DiskCache); dcache != "" && !strings.EqualFold(dcache, "default") {
			return errors.New(i18n.T(loc, "validate.disk_cache_requires_runtime"))
		}
		if reims.IsWindowsRawDevicePath(opts.Disk) {
			return errors.New(i18n.T(loc, "validate.raw_disk_requires_runtime"))
		}
	}
	if opts.Name == "" {
		opts.Name = req.Name
	}
	if opts.Dir == "" {
		opts.Dir = req.Dir
	}
	applyAutoResolution := opts.AutoResolution != nil && *opts.AutoResolution && vmstart.SupportsAutoResolution(opts.Graphics)
	if applyAutoResolution {
		opts.Resolution, _ = host.RecommendAutoResolution(host.PrimaryDisplayOf(host.ConnectedDisplays()), opts.Borderless != nil && *opts.Borderless, c.DisplayFixedMode)
	}
	startAfterCreate := opts.Start && (applyAutoResolution || host.IsWindowsWholeDiskPath(opts.Disk))
	if startAfterCreate {
		opts.Start = false
	}
	if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedBootAssets, stderr); err != nil {
		return err
	}
	if err := c.Create(ctx, opts, stdout, stderr); err != nil {
		return err
	}
	vmDir := opts.Dir
	if det, err := c.Show(ctx, opts.Name); err == nil && det.Directory != "" {
		vmDir = det.Directory
	}
	if vmDir == "" {
		cfg := d.getConfig()
		vmDir = filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", opts.Name)
	}
	if err := driver.WriteOwnerDriver(vmDir, d.ID()); err != nil {
		return err
	}
	if applyAutoResolution {
		if _, err := vmstart.SaveVMAutoResolution(vmDir, true); err != nil {
			return err
		}
	}
	if startAfterCreate {
		_, err := d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(d.ID(), opts.Name), Stdout: stdout, Stderr: stderr})
		return err
	}
	return nil
}

func (d *ReimsMacOSDriver) ValidateSet(ctx context.Context, req driver.SetRequest) []driver.ValidationIssue {
	var opts reims.SetOpts
	if err := decodeMap(req.Changes, &opts); err != nil {
		return []driver.ValidationIssue{{Field: "changes", Message: err.Error()}}
	}
	opts.Name = req.Name
	var cur reims.VMDetail
	if d.fyRun {
		if dir, err := d.vmDir(req.Name); err == nil {
			cur, _, _ = d.fyDetail(req.Name, dir)
		}
	} else if c, err := d.client(); err == nil {
		if det, err := c.Show(ctx, req.Name); err == nil {
			cur = det
		}
	}
	cfg := d.getConfig()
	rep := host.Inspect(cfg.DataRoot)
	issues := reims.ValidateSet(opts, cur, rep, cfg.Locale)
	out := make([]driver.ValidationIssue, 0, len(issues))
	for _, is := range issues {
		out = append(out, driver.ValidationIssue{Field: is.Field, Message: is.Message})
	}
	return out
}

func (d *ReimsMacOSDriver) Set(ctx context.Context, req driver.SetRequest, stdout, stderr io.Writer) error {
	if d.fyRun {
		return d.setFyRun(ctx, req)
	}
	c, active, err := d.startClient()
	if err != nil {
		return err
	}
	var opts reims.SetOpts
	if err := decodeMap(req.Changes, &opts); err != nil {
		return err
	}
	if !active.Manifest.HasCapability("win32-native-aio") {
		if cache := strings.TrimSpace(opts.DiskCache); cache != "" && !strings.EqualFold(cache, "default") {
			return errors.New(i18n.T(i18n.EffectiveLocale(d.getConfig().Locale), "validate.disk_cache_requires_runtime"))
		}
		// No --disk-cache flag here. Leave the saved q35.disk_cache to
		// reims-ctl's unknown-key preservation (001c9e074b, Vm::save).
		opts.DiskCache = ""
	}
	opts.Name = req.Name
	cur, release, err := startprep.LockMutableVM(ctx, c, req.Name)
	if err != nil {
		return err
	}
	defer release()
	if cur.State != "running" && cur.State != "paused" && opts.Graphics != "" && opts.Graphics != cur.Graphics {
		if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedOpenCoreAssets, stderr); err != nil {
			return err
		}
	}
	return ApplyVMOptions(ctx, c, cur, opts, stdout, stderr, func(cur reims.VMDetail) error {
		live := cur.State == "running" || cur.State == "paused"
		if opts.GuestLang == "" && (live || opts.Graphics == "" || opts.Graphics == cur.Graphics) {
			return nil
		}
		prep, err := startprep.New(d.getConfig(), func(line string) {
			if stdout != nil {
				_, _ = fmt.Fprintln(stdout, line)
			}
		})
		if err != nil {
			return err
		}
		if opts.GuestLang != "" {
			return prep.ApplyGuestLang(ctx, cur.Directory, opts.GuestLang, live)
		}
		prep.ReplayGuestLang(ctx, cur.Directory)
		return nil
	})
}

func (d *ReimsMacOSDriver) Stop(ctx context.Context, name string, force bool, stdout, stderr io.Writer) error {
	if d.fyRun {
		return d.stopFyRun(ctx, name, force)
	}
	c, err := d.client()
	if err != nil {
		return err
	}
	release, err := startprep.LockVMForStop(ctx, c, name, force)
	if err != nil {
		return err
	}
	defer release()
	if force {
		return c.StopForce(ctx, name, stdout, stderr)
	}
	return c.Stop(ctx, name, stdout, stderr)
}

func (d *ReimsMacOSDriver) Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error {
	if d.fyRun {
		return d.deleteFyRun(ctx, name, keepFiles)
	}
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.Delete(ctx, name, keepFiles, stdout, stderr)
}

func (d *ReimsMacOSDriver) InvokeAction(ctx context.Context, vmName, action string, params map[string]any) (any, error) {
	if d.fyRun {
		return d.fyAction(ctx, vmName, action, params)
	}
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	switch action {
	case "eject":
		_, release, err := startprep.LockMutableVM(ctx, c, vmName)
		if err != nil {
			return nil, err
		}
		defer release()
		return nil, c.Eject(ctx, vmName, io.Discard, io.Discard)
	case "insert":
		path, _ := params["path"].(string)
		if path == "" {
			return nil, fmt.Errorf("insert requires a non-empty path")
		}
		_, release, err := startprep.LockMutableVM(ctx, c, vmName)
		if err != nil {
			return nil, err
		}
		defer release()
		return nil, c.Insert(ctx, vmName, path, io.Discard, io.Discard)
	case "enter_recovery":
		return d.enterRecovery(ctx, vmName)
	case "finish_install":
		return d.finishInstall(ctx, vmName)
	case "upgrade_nvme":
		det, release, err := startprep.LockMutableVM(ctx, c, vmName)
		if err != nil {
			return nil, err
		}
		defer release()
		if det.HasInstaller {
			return nil, fmt.Errorf("exit recovery mode before switching disk controller")
		}
		return nil, c.Set(ctx, reims.SetOpts{Name: vmName, DiskController: "nvme"}, io.Discard, io.Discard)
	default:
		return nil, fmt.Errorf("unknown macOS action %q", action)
	}
}

func (d *ReimsMacOSDriver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	if d.fyRun {
		dir, err := d.vmDir(name)
		if err != nil {
			return "", err
		}
		return (fyrun.Manager{}).ReadLogs(dir, serial)
	}
	c, err := d.client()
	if err != nil {
		return "", err
	}
	return c.ReadLogs(ctx, name, serial)
}

func decodeMap(m map[string]any, dst any) error {
	if len(m) == 0 {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal options: %w", err)
	}
	return json.Unmarshal(raw, dst)
}

func (d *ReimsMacOSDriver) deleteFyRun(ctx context.Context, name string, keep bool) error {
	var dir string
	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	err := d.store().UpdateRegistry(ctx, func(reg *registry.Registry) error {
		for i, e := range reg.VMs {
			if e.Name != name {
				continue
			}
			dir = e.Dir
			if !filepath.IsAbs(dir) || filepath.Dir(dir) == dir {
				return errors.New("unsafe VM directory")
			}
			var err error
			unlock, err = reims.LockVMDirectory(dir)
			if err != nil {
				return err
			}
			if err = d.checkFyMutable(dir, name); err != nil {
				return err
			}
			if !keep {
				if driver.ReadOwnerDriver(dir) != d.ID() {
					return errors.New("cannot remove unowned VM files; unregister with keep-files instead")
				}
				cfg := d.getConfig()
				for _, other := range reg.VMs {
					if other.Name != name && insideVMDir(dir, other.Dir) {
						return fmt.Errorf("VM directory contains %s", other.Name)
					}
				}
				if insideVMDir(dir, cfg.DataRoot) {
					return errors.New("refusing to delete data root")
				}
				det, _, err := d.fyDetail(name, dir)
				if err != nil {
					return err
				}
				releaseDisk, err := d.lockFyDisk(ctx, det)
				if err != nil {
					return err
				}
				releaseVM := unlock
				unlock = func() { releaseDisk(); releaseVM() }
			}
			reg.VMs = slices.Delete(reg.VMs, i, i+1)
			return nil
		}
		return os.ErrNotExist
	})
	if err != nil || keep {
		return err
	}
	unlock()
	unlock = nil
	return os.RemoveAll(dir)
}

func insideVMDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}
