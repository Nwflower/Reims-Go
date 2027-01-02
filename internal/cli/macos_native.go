package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func defaultMacOSGuestLang(loc i18n.Locale) string { return opencore.DefaultGuestLang(loc) }

func probeMacOSFyRun(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string) error {
	var p fyrun.Probe
	fs := flag.NewFlagSet("vm fyrun-probe", flag.ContinueOnError)
	fs.StringVar(&p.Executable, "fyrun-exe", "", "trusted FyRun executable (default: installed fyrun)")
	fs.StringVar(&p.Graphics, "gpu-dll", "", "trusted reims_vgpu_c.dll")
	fs.StringVar(&p.ROM, "gpu-rom", "", "ReimsGraphics PCI option ROM")
	fs.StringVar(&p.Output, "out", "", "new directory for logs and final frame")
	fs.IntVar(&p.Seconds, "seconds", 60, "guest observation time in seconds (1–1800)")
	fs.IntVar(&p.CPUs, "cpus", 0, "override guest CPU count for this probe only (1–64, default: VM setting)")
	fs.BoolVar(&p.Stdio, "control-stdio", false, "connect trusted local controller to FyRun JSON lines v1")
	fs.BoolVar(&p.Verbose, "verbose-boot", false, "enable XNU diagnostics on a disposable OpenCore copy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || p.Output == "" || p.Graphics == "" || p.ROM == "" {
		return errors.New("usage: reims-go vm fyrun-probe --gpu-dll <dll> --gpu-rom <rom> --out <new-dir> [--fyrun-exe <exe>] [--seconds 60] [--cpus <count>] [--control-stdio] [--verbose-boot] <name>")
	}
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt)
	defer cancel()
	return p.Run(ctx, cfg, fs.Arg(0))
}

func defaultCreateDriver() string {
	if guest.UsesAppleVirtualization() {
		return guest.AppleDriverID()
	}
	return driver.BuiltinReimsMacOSDriverID
}

func isAppleCreateDriver(id string) bool { return id == guest.AppleDriverID() }

func nativeVirtualizationStatus(ctx context.Context) *host.AppleVirtualizationStatus {
	if !guest.UsesAppleVirtualization() {
		return nil
	}
	var cache hostsvc.ProbeCache
	defer cache.Invalidate(true)
	return cache.Check(ctx, nil, guest.ProbeAppleVirtualization)
}

func requireDirectNetwork(vm driver.VMInfo) error {
	if vm.Ref().DriverID != driver.BuiltinReimsMacOSDriverID {
		return nil
	}
	mode, _ := vm.DriverData["network_mode"].(string)
	extra, _ := vm.DriverData["extra_args"].(string)
	return checkDirectBridge(vm.Directory, mode, extra)
}

func checkDirectBridge(dir, mode, extra string) error {
	if mode == "bridge" || reims.PacketBridgeSocket(extra) != "" || reims.PacketBridgePort(extra) > 0 {
		return networkmsg.Error("cli_managed_required", nil)
	}
	if !strings.Contains(extra, reims.PacketBridgeID) {
		return nil
	}
	record, err := reims.ReadNetworkRecord(dir)
	if err != nil {
		return err
	}
	return record.CheckManagedBridge(extra)
}

// checkDirectMacOSNetwork 由驱动在持有操作锁时再次检查，避免配置在解析后被切换。
func checkDirectMacOSNetwork(ctx context.Context, cfg *config.Config, name string) error {
	prep, err := startprep.New(*cfg, nil)
	if err != nil {
		return err
	}
	d, err := prep.Client.Show(ctx, name)
	if err != nil {
		return err
	}
	return checkDirectBridge(d.Directory, d.NetworkMode, d.ExtraArgs)
}

func requireCLIMacOSEnabled(cfg *config.Config, loc i18n.Locale) error {
	st, err := plugin.NewStateStore(plugin.NewPluginsLayout(cfg.DataRoot).Root).Load()
	if err != nil {
		return err
	}
	if entry := st.Plugins[guest.ID]; entry != nil && !entry.Enabled {
		return errors.New(i18n.T(loc, "err.macos.disabled"))
	}
	return nil
}

type macOSCreateFlags struct {
	macos     *string
	diskMode  *string
	diskCache *string
	defaults  *string
	capture   *bool
	logs      *bool
	guestLang *string
}

func registerMacOSCreateFlags(fs *flag.FlagSet, loc i18n.Locale) macOSCreateFlags {
	return macOSCreateFlags{
		macos:     fs.String("macos", "tahoe", "macOS version (e.g. tahoe)"),
		diskMode:  fs.String("disk-mode", "", "Existing disk attach mode (copy, in-place)"),
		diskCache: fs.String("disk-cache", "", "Disk I/O cache mode (default, writeback, none, unsafe)"),
		defaults:  fs.String("defaults", "", "Default configuration profile (recommended)"),
		capture:   fs.Bool("capture", false, "Capture keyboard and mouse on window click"),
		logs:      fs.Bool("logs", true, "Keep graphics and serial logs"),
		guestLang: fs.String("guest-lang", defaultMacOSGuestLang(loc), "macOS boot/recovery language prev-lang:kbd (e.g. zh-Hans:0, en-US:0)"),
	}
}

func (f macOSCreateFlags) options(fs *flag.FlagSet, name, dir string, cpus int, mem, diskSize, disk, gpu string) macOSCreateOptions {
	explicit := make(map[string]bool)
	if fs != nil {
		fs.Visit(func(fl *flag.Flag) {
			explicit[fl.Name] = true
		})
	}
	return macOSCreateOptions{
		Name:      name,
		Dir:       dir,
		MacOS:     *f.macos,
		CPUs:      cpus,
		Memory:    mem,
		DiskSize:  diskSize,
		Disk:      disk,
		DiskMode:  *f.diskMode,
		DiskCache: *f.diskCache,
		GPU:       gpu,
		Capture:   *f.capture,
		Logs:      *f.logs,
		GuestLang: *f.guestLang,
		Defaults:  *f.defaults,
		Explicit:  explicit,
	}
}

// macOSCreateOptions is the CLI-neutral input to the native macOS create flow.
type macOSCreateOptions struct {
	Name, Dir, MacOS, Memory, DiskSize, Disk, DiskMode, DiskCache, GPU, GuestLang, Defaults string
	CPUs                                                                                    int
	Capture, Logs                                                                           bool
	Explicit                                                                                map[string]bool
}

func resolveMacOSCreateOpts(in macOSCreateOptions, rep host.Report, loc i18n.Locale, fixedModeSupported, captureSupported bool) (reims.CreateOpts, error) {
	mode := strings.ToLower(strings.TrimSpace(in.Defaults))
	if mode == "" {
		capture := in.Capture
		logs := in.Logs
		return reims.CreateOpts{
			Name:      in.Name,
			Dir:       in.Dir,
			MacOS:     in.MacOS,
			CPUs:      in.CPUs,
			Memory:    in.Memory,
			DiskSize:  in.DiskSize,
			Disk:      in.Disk,
			DiskMode:  in.DiskMode,
			DiskCache: in.DiskCache,
			GPU:       in.GPU,
			Capture:   &capture,
			Logs:      &logs,
			GuestLang: strings.TrimSpace(in.GuestLang),
			Start:     false,
		}, nil
	}
	if mode != "recommended" {
		return reims.CreateOpts{}, fmt.Errorf("invalid --defaults value %q (supported: recommended)", in.Defaults)
	}

	sourceMode := "apple"
	if strings.TrimSpace(in.Disk) != "" {
		sourceMode = "disk"
	}
	macOSInput := ""
	if in.Explicit["macos"] {
		macOSInput = in.MacOS
	}
	plan, err := reims.BuildCreatePlan(reims.CreatePlanInput{
		SourceMode:         sourceMode,
		MacOSVersion:       macOSInput,
		Host:               rep,
		Locale:             loc,
		FixedModeSupported: fixedModeSupported,
		CaptureSupported:   captureSupported,
	})
	if err != nil {
		return reims.CreateOpts{}, err
	}

	autoRes := plan.AutoResolution
	borderless := plan.Borderless
	audio := plan.Audio
	network := plan.Network
	logsVal := plan.Logs
	var capturePtr *bool
	if plan.Capture != nil {
		v := *plan.Capture
		capturePtr = &v
	}

	opts := reims.CreateOpts{
		Name:           in.Name,
		Dir:            in.Dir,
		SourceMode:     plan.SourceMode,
		MacOS:          plan.MacOSVersion,
		CPUs:           plan.CPUs,
		Memory:         plan.Memory,
		DiskSize:       plan.DiskSize,
		Disk:           in.Disk,
		DiskMode:       in.DiskMode,
		DiskCache:      in.DiskCache,
		DiskController: plan.DiskController,
		Graphics:       plan.Graphics,
		GPU:            plan.GPU,
		Resolution:     plan.Resolution,
		AutoResolution: &autoRes,
		Displays:       plan.Displays,
		Borderless:     &borderless,
		Capture:        capturePtr,
		Audio:          &audio,
		Network:        &network,
		NetworkMode:    plan.NetworkMode,
		SSHPort:        plan.SSHPort,
		Logs:           &logsVal,
		GuestLang:      plan.GuestLang,
		Start:          false,
	}
	if in.Explicit["macos"] {
		opts.MacOS = strings.TrimSpace(in.MacOS)
	}
	if in.Explicit["cpus"] {
		opts.CPUs = in.CPUs
	}
	if in.Explicit["memory"] {
		opts.Memory = in.Memory
	}
	if in.Explicit["disk-size"] {
		opts.DiskSize = in.DiskSize
	}
	if in.Explicit["gpu"] {
		opts.GPU = in.GPU
	}
	if in.Explicit["capture"] {
		v := in.Capture
		opts.Capture = &v
	}
	if in.Explicit["logs"] {
		v := in.Logs
		opts.Logs = &v
	}
	if in.Explicit["guest-lang"] {
		opts.GuestLang = strings.TrimSpace(in.GuestLang)
	}
	return opts, nil
}

func macOSCreation(target string, opts reims.CreateOpts, fixedMode bool, log func(string)) vmsvc.MacOSCreate {
	return vmsvc.MacOSCreate{
		Target: target, Release: opts.MacOS, FromDisk: opts.SourceMode == "disk" || strings.TrimSpace(opts.Disk) != "",
		Graphics: opts.Graphics, AutoResolution: opts.AutoResolution, Borderless: opts.Borderless,
		FixedMode: fixedMode, Displays: host.ConnectedDisplays,
		WriteRelease: reims.WriteReleaseRecord, Log: log,
	}
}

func createMacOSVM(ctx context.Context, cfg *config.Config, loc i18n.Locale, in macOSCreateOptions, startAfterCreate, waitAfterStart, headlessStart, viaWindow bool) error {
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	if mode := strings.ToLower(strings.TrimSpace(in.Defaults)); mode != "" && mode != "recommended" {
		return fmt.Errorf("invalid --defaults value %q (supported: recommended)", in.Defaults)
	}
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		return createMacOSVMFyRun(ctx, cfg, loc, in, startAfterCreate, waitAfterStart, headlessStart, viaWindow)
	}
	prep, err := startprep.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
	if err != nil {
		return err
	}
	if !prep.Runtime.Manifest.HasCapability("win32-native-aio") {
		if dcache := strings.TrimSpace(in.DiskCache); dcache != "" && !strings.EqualFold(dcache, "default") {
			return errors.New(i18n.T(loc, "validate.disk_cache_requires_runtime"))
		}
		if reims.IsWindowsRawDevicePath(in.Disk) {
			return errors.New(i18n.T(loc, "validate.raw_disk_requires_runtime"))
		}
	}
	client := prep.Client
	var rep host.Report
	if strings.EqualFold(strings.TrimSpace(in.Defaults), "recommended") {
		rep = host.Inspect(cfg.DataRoot)
	}
	opts, err := resolveMacOSCreateOpts(in, rep, loc, client.DisplayFixedMode, client.AllowsSetCapture())
	if err != nil {
		return err
	}
	existingVMs, err := client.List(ctx)
	if err != nil {
		return fmt.Errorf("check existing VMs before create: %w", err)
	}
	if issue := reims.ValidateCreateTargetDir(cfg.XDGDataDir(), opts, existingVMs, loc); issue != nil {
		return errors.New(issue.Message)
	}
	target := reims.ResolveCreateTargetDir(cfg.XDGDataDir(), opts)
	lock, err := vmsvc.LockCreateTarget(target, reims.ErrVMOperationBusy)
	if err != nil {
		return err
	}
	defer lock.Close()
	log := func(line string) { fmt.Fprintln(os.Stderr, line) }
	if err := vmsvc.PrefetchBootAssets(ctx, installer.ShouldPrefetchBootAssets(prep.Runtime.Manifest.UtilCommit, prep.Runtime.Manifest.UtilVersion), func() error {
		return installer.EnsureCachedAssets(ctx, cfg.XDGCacheDir(), installer.PinnedBootAssets, nil, nil)
	}, log); err != nil {
		return err
	}
	creation := macOSCreation(target, opts, client.DisplayFixedMode, log)
	opts.Resolution = creation.Resolution(opts.Resolution)
	if err := vmsvc.CheckCreateTarget(target); err != nil {
		return err
	}
	if err := client.Create(ctx, opts, os.Stdout, os.Stderr); err != nil {
		return err
	}
	det, _ := client.Show(ctx, opts.Name)
	createdDir, err := creation.Record(det.Directory)
	if err != nil {
		if createdDir == "" {
			return err
		}
		fmt.Fprintf(os.Stderr, "Warning: could not save auto-resolution setting: %v\n", err)
	}
	if postSet, ok := reims.PostCreateSetOptsWithCapture(opts, client.AllowsSetCapture()); ok {
		if err := client.Set(ctx, postSet, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not apply post-create defaults: %v\n", err)
		}
	}
	if opts.GuestLang != "" {
		if err := prep.ApplyGuestLang(ctx, createdDir, opts.GuestLang, false); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not apply macOS language (%s): %v\n", opts.GuestLang, err)
		}
	}
	if startAfterCreate {
		if err := startVMWithWait(ctx, cfg, driver.BuiltinReimsMacOSDriverID, in.Name, viaWindow, waitAfterStart, headlessStart); err != nil {
			return err
		}
	}
	fmt.Println("\n" + i18n.T(loc, "vm.install_guide.title"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step1"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step2"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step3", in.Name))
	return nil
}

func newMacOSConsoleManager(resolve func(context.Context, string) string) *console.Manager {
	return console.NewManagerWithResolver(resolve).WithFyRun(func(endpoint string) console.FyRunClient {
		return fyrun.ConsoleClient{Endpoint: endpoint}
	})
}

func resolveMacOSConsoleEndpoint(vmDir, fallbackQMP string) string {
	if st, ok := (fyrun.Manager{}).InspectRunning(vmDir); ok {
		ep := strings.TrimSpace(st.Endpoint)
		if ep == "" {
			ep = fyrun.ControlEndpoint(vmDir)
		}
		return "fyrun://" + ep
	}
	return fallbackQMP
}

func resolveRegisteredMacOSVMDir(dataRoot, name string) (string, error) {
	entries, err := (registry.Store{Dir: registry.Dir(dataRoot)}).ListRegistered()
	if err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	for _, entry := range entries {
		if entry.Name == name {
			return entry.Dir, nil
		}
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name, name) {
			return entry.Dir, nil
		}
	}
	return "", fmt.Errorf("macOS VM %q not found in registry", name)
}

func typeMacOSVM(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: reims-go vm type <name> [text]  (no text: read stdin)")
	}
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	text := strings.Join(args[2:], " ")
	if len(args) < 3 {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = strings.TrimRight(string(raw), "\r\n")
	}
	vmDir := ""
	fallbackQMP := ""
	if regDir, err := resolveRegisteredMacOSVMDir(cfg.DataRoot, args[1]); err == nil && (fyrun.Manager{}).IsRunning(regDir) {
		vmDir = regDir
	} else {
		prep, err := startprep.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
		if err != nil {
			return err
		}
		detail, err := prep.Client.Show(ctx, args[1])
		if err != nil {
			return err
		}
		vmDir = detail.Directory
		fallbackQMP = detail.ControlSocket(cfg.TempDir()).Resolve()
	}
	mgr := newMacOSConsoleManager(func(context.Context, string) string {
		return resolveMacOSConsoleEndpoint(vmDir, fallbackQMP)
	})
	defer mgr.Close()
	n, err := mgr.TypeText(ctx, vmDir, text, nil)
	if err != nil {
		return err
	}
	fmt.Println(i18n.T(loc, "vm.typed", n))
	return nil
}

const openCorePreFyRunBackupName = macosdriver.OpenCorePreFyRunBackupName

type macOSFyRunMigrateBackend struct {
	dataRoot string
	migrator macosdriver.FyRunMigrator
}

func newMacOSFyRunMigrateBackend(cfg *config.Config, requireFyRunExe bool) (vmMigrateBackend, error) {
	fyRunExe, _, err := (fyrun.Manager{Config: cfg}).ResolveExecutable()
	if err != nil && requireFyRunExe {
		return nil, err
	}
	migrator := macosdriver.FyRunMigrator{
		Store:    registry.Store{Dir: registry.Dir(cfg.DataRoot)},
		FyRunExe: fyRunExe,
		ResolveUpgradeOpts: func(ctx context.Context) (opencore.UpgradeOptions, error) {
			cache := installer.OpenCoreAssetCache{
				XDGCacheDir: cfg.XDGCacheDir(),
				OnUpdate: func(u installer.Update) {
					if msg := strings.TrimSpace(u.Message); msg != "" {
						fmt.Fprintln(os.Stderr, msg)
					}
				},
			}
			assets, err := cache.EnsureOpenCoreAssets(ctx)
			if err != nil {
				return opencore.UpgradeOptions{}, err
			}
			return opencore.UpgradeOptions{
				OpenCoreZip:        assets.OpenCoreZip,
				BinaryDataZip:      assets.BinaryDataZip,
				LiluKextPath:       assets.Kexts.LiluKextDir,
				VirtualSMCKextPath: assets.Kexts.VirtualSMCKextDir,
			}, nil
		},
	}
	return &macOSFyRunMigrateBackend{dataRoot: cfg.DataRoot, migrator: migrator}, nil
}

func (b *macOSFyRunMigrateBackend) ResolveVMDir(name string) (string, error) {
	return resolveRegisteredMacOSVMDir(b.dataRoot, name)
}

func (b *macOSFyRunMigrateBackend) Preflight(ctx context.Context, vmDir string) (vmMigrateReport, error) {
	rep, err := b.migrator.Preflight(ctx, vmDir)
	if err != nil {
		return vmMigrateReport{}, err
	}
	return convertMigrationReport(rep), nil
}

func (b *macOSFyRunMigrateBackend) Migrate(ctx context.Context, vmDir string, discardLegacySuspend, upgradeNVMe bool) error {
	return b.migrator.Migrate(ctx, vmDir, macosdriver.MigrateOptions{
		DiscardLegacySuspend:  discardLegacySuspend,
		UpgradeStorageBusNVMe: upgradeNVMe,
	})
}

func (b *macOSFyRunMigrateBackend) Rollback(ctx context.Context, vmDir string) error {
	return b.migrator.Rollback(ctx, vmDir)
}

func convertMigrationReport(rep macosdriver.MigrationReport) vmMigrateReport {
	blockers := make([]vmMigrateBlocker, 0, len(rep.Blockers))
	for _, blk := range rep.Blockers {
		blockers = append(blockers, vmMigrateBlocker{
			Code:            string(blk.Code),
			Message:         blk.Message,
			Acknowledgeable: blk.Acknowledgeable,
			Choices:         append([]string(nil), blk.Choices...),
		})
	}
	return vmMigrateReport{
		VMDir:                rep.VMDir,
		Ready:                rep.Ready,
		CanMigrate:           rep.CanMigrate,
		Blockers:             blockers,
		Actions:              append([]string(nil), rep.Actions...),
		FyRunRunning:         rep.FyRunRunning,
		ActiveQEMUPID:        rep.ActiveQEMUPID,
		LegacySuspend:        rep.LegacySuspend,
		LegacySuspendFormats: append([]string(nil), rep.LegacySuspendFormats...),
		MidInstallSATA:       rep.MidInstallSATA,
		StorageBus:           rep.StorageBus,
		NeedsStorageBusNVMe:  rep.NeedsStorageBusNVMe,
		Disk: vmMigrateDisk{
			Path:             rep.Disk.Path,
			Format:           rep.Disk.Format,
			Compatible:       rep.Disk.Compatible,
			Valid:            rep.Disk.Valid,
			IncompatibleZstd: rep.Disk.IncompatibleZstd,
			BackingFile:      rep.Disk.BackingFile,
			SnapshotCount:    rep.Disk.SnapshotCount,
			Errors:           append([]string(nil), rep.Disk.Errors...),
		},
		OpenCore: vmMigrateOpenCore{
			Path:           rep.OpenCorePath,
			BackupPath:     rep.OpenCoreBackupPath,
			BackupExists:   rep.OpenCoreBackupExists,
			State:          string(rep.OpenCoreState),
			Classification: string(rep.OpenCoreStatus.Classification),
			Ready:          rep.OpenCoreStatus.Ready,
			CanAutoUpgrade: rep.OpenCoreStatus.CanAutoUpgrade,
			CustomReasons:  append([]string(nil), rep.OpenCoreStatus.CustomReasons...),
			Issues:         append([]string(nil), rep.OpenCoreStatus.Issues...),
		},
	}
}

func cmdVMMacOSProvision(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string) error {
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	fs := flag.NewFlagSet("vm provision", flag.ContinueOnError)
	fullName := fs.String("full-name", "", "macOS account display name (printable ASCII)")
	accountName := fs.String("account", "", "macOS short account name (^[a-z][a-z0-9_-]{0,31}$)")
	password := fs.String("password", "", "macOS account password (4+ printable ASCII; hashed via PBKDF2, never stored in plaintext)")
	passwordStdin := fs.Bool("password-stdin", false, "Read account password from stdin")
	appearance := fs.String("appearance", "auto", "macOS appearance (auto|light|dark)")
	agreeSLA := fs.Bool("agree-sla", false, "Confirm Apple macOS software license agreement")
	installTools := fs.Bool("install-guest-tools", false, "Include Guest Tools in offline provisioning")
	noGuestTools := fs.Bool("no-guest-tools", false, "Skip pre-staging Reims Guest Tools")
	clearImg := fs.Bool("clear", false, "Securely wipe and remove the VM's REIMSPROV image")
	statusOnly := fs.Bool("status", false, "Print whether the VM currently has a staged REIMSPROV image")

	vmName := ""
	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		vmName = strings.TrimSpace(args[0])
		parseArgs = args[1:]
	}
	if err := fs.Parse(parseArgs); err != nil {
		return err
	}
	if vmName == "" && fs.NArg() > 0 {
		vmName = strings.TrimSpace(fs.Arg(0))
	}
	if vmName == "" {
		return errors.New("usage: reims-go vm provision <vm> --full-name <ascii> --account <ascii> (--password <ascii> | --password-stdin) --agree-sla [--appearance auto|light|dark] [--install-guest-tools | --no-guest-tools] | --clear | --status")
	}

	prep, err := startprep.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
	if err != nil {
		return err
	}

	if *statusOnly {
		det, err := prep.Client.Show(ctx, vmName)
		if err != nil {
			return err
		}
		if strings.TrimSpace(det.Directory) == "" {
			return fmt.Errorf("VM %q directory is unavailable", vmName)
		}
		if installer.HasProvisionImage(det.Directory) {
			fmt.Printf("REIMSPROV staged: %s\n", installer.ProvisionImagePath(det.Directory))
		} else {
			fmt.Printf("REIMSPROV not staged for %s\n", det.Name)
		}
		return nil
	}

	pw := *password
	if !*clearImg && *passwordStdin {
		raw, rerr := io.ReadAll(os.Stdin)
		if rerr != nil {
			return rerr
		}
		pw = strings.TrimRight(string(raw), "\r\n")
	}
	defer func() { pw = "" }()

	// Serialize CLI provisioning mutations with concurrent VM deletion so
	// REIMSPROV cannot be written after a delete wipe or recreate a deleted dir.
	unlockReg, err := prep.Client.LockDeleteRegistry(ctx)
	if err != nil {
		return err
	}
	defer unlockReg()

	det, err := prep.Client.Show(ctx, vmName)
	if err != nil {
		return err
	}
	if strings.TrimSpace(det.Directory) == "" {
		return fmt.Errorf("VM %q directory is unavailable", vmName)
	}
	if *clearImg {
		if det.State == "running" || det.State == "paused" {
			return fmt.Errorf("cannot clear REIMSPROV while VM %q is %s; stop the VM first", det.Name, det.State)
		}
		if err := installer.SecureRemoveProvisionImage(det.Directory); err != nil {
			return err
		}
		if stripped := reims.StripProvisionArgs(det.ExtraArgs); stripped != det.ExtraArgs {
			if err := prep.Client.Set(ctx, reims.SetOpts{Name: det.Name, ExtraArgs: &stripped}, io.Discard, io.Discard); err != nil {
				return fmt.Errorf("REIMSPROV image cleared for VM %q, but failed to remove its mount arguments: %w", det.Name, err)
			}
		}
		fmt.Printf("Securely wiped REIMSPROV for %s.\n", det.Name)
		return nil
	}
	if err := vmsvc.CheckProvisionTarget(det.Name, det.Directory, det.State, installer.HasProvisionImage); err != nil {
		return err
	}

	pCfg := installer.ProvisionConfig{
		FullName:    *fullName,
		AccountName: *accountName,
		Password:    pw,
		Appearance:  *appearance,
		SLAAccepted: *agreeSLA,
	}
	choice := builtin.StoredGuestChoice(cfg.DataRoot, det.Name)
	imgPath, err := vmsvc.PrepareProvision(vmsvc.ProvisionOptions{
		Dir: det.Directory, Name: det.Name, SharedDir: filepath.Join(cfg.SharedDir(), det.Name),
		InstallTools: *installTools && !*noGuestTools && (choice == nil || *choice),
		Validate:     func() error { return installer.ValidateProvisionConfig(&pCfg) },
		Log:          func(line string) { fmt.Fprintln(os.Stderr, line) },
		Build:        func() (string, error) { return installer.BuildProvisionDiskImage(det.Directory, pCfg) },
	}, &pCfg.GuestTools)
	if err != nil {
		return err
	}
	fmt.Printf("REIMSPROV image ready: %s\n", imgPath)
	fmt.Printf("Account: %s (%s), appearance=%s, guest_tools=%v\n", pCfg.AccountName, pCfg.FullName, pCfg.Appearance, len(pCfg.GuestTools) > 0)
	if det.State == "running" {
		fmt.Println("Note: VM is currently running; stop and start it so QEMU attaches /Volumes/REIMSPROV.")
	} else {
		fmt.Printf("Next: start %s into Recovery and run `sh /Volumes/REIMSHELP/install.sh` (auto-detects /Volumes/REIMSPROV/provision.pkg).\n", det.Name)
	}
	return nil
}

// vmImport registers an existing reims-ctl VM directory in this data root.
func vmImport(cfg *config.Config, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: reims-go vm import <directory>")
	}
	vm, err := reims.RegisterVMDirectory(cfg.DataRoot, args[0])
	if err != nil {
		return err
	}
	return printJSON(vm)
}
