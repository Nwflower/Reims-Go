package app

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/goldengate"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/installer"
	"github.com/Nwflower/reims-go/internal/opencore"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type GoldenGateStatus struct {
	Supported          bool                `json:"supported"`
	Reason             string              `json:"reason"`
	Build              string              `json:"build"`
	MacOSVersion       string              `json:"macOSVersion"`
	DonorBuild         string              `json:"donorBuild"`
	MinTargetDiskGiB   int                 `json:"minTargetDiskGiB"`
	MinBuildFreeGiB    int                 `json:"minBuildFreeGiB"`
	RuntimeCommit      string              `json:"runtimeCommit"`
	PrebuiltKextsDir   string              `json:"prebuiltKextsDir"`
	PrebuiltKextsReady bool                `json:"prebuiltKextsReady"`
	StoppedDonorVMs    []string            `json:"stoppedDonorVMs"`
	Manifest           goldengate.Manifest `json:"manifest"`
}

func (s GoldenGateStatus) String() string {
	if !s.Supported {
		return fmt.Sprintf("macOS %s (%s) unavailable: %s", s.MacOSVersion, s.Build, s.Reason)
	}
	return fmt.Sprintf("macOS %s (%s) experimental, runtime %s, Reims kexts ready: %t, stopped donors: %s",
		s.MacOSVersion, s.Build, s.RuntimeCommit, s.PrebuiltKextsReady, strings.Join(s.StoppedDonorVMs, ", "))
}

type goldenGateHooks struct {
	ctx      context.Context
	log      func(string)
	start    func(string) error
	assemble func(context.Context, goldenGateSession) error
}

func init() {
	cli.RegisterGoldenGateBackend(func(cfg *config.Config, ctx context.Context, log func(string), start func(string) error) cli.GoldenGateBackend {
		a := &App{cfg: cfg, goldenGate: goldenGateHooks{ctx: ctx, log: log, start: start}}
		return cli.GoldenGateBackend{
			Status:  func() (fmt.Stringer, error) { return a.GoldenGateStatus() },
			Inspect: a.InspectGoldenGateIPSW,
			Import:  a.ImportGoldenGateVM,
			Build:   a.BuildGoldenGateVM,
		}
	})
}

func (a *App) goldenGateConfig() config.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return *a.cfg
}

func (a *App) goldenGateContext() context.Context {
	if a.goldenGate.ctx != nil {
		return a.goldenGate.ctx
	}
	return a.baseCtx()
}

func (a *App) GoldenGateStatus() (GoldenGateStatus, error) {
	cfg := a.goldenGateConfig()
	manifest := goldengate.DefaultManifest()
	status := GoldenGateStatus{
		Build: manifest.Build, MacOSVersion: manifest.MacOSVersion, DonorBuild: manifest.DonorBuild,
		MinTargetDiskGiB: goldengate.MinTargetDiskGiB, MinBuildFreeGiB: goldengate.MinBuildFreeGiB,
		Manifest: manifest, StoppedDonorVMs: []string{},
	}
	dir, err := goldenGatePrebuilt(&cfg)
	if err != nil {
		return status, err
	}
	status.PrebuiltKextsDir, status.PrebuiltKextsReady = dir, dir != ""

	active, err := rt.ResolveActive(&cfg)
	if err != nil {
		status.Reason = err.Error()
		return status, nil
	}
	status.RuntimeCommit = active.Commit
	c := reims.NewClient(&cfg, *active)
	ctx := a.goldenGateContext()
	if err := checkGoldenGateRuntime(ctx, c, active); err != nil {
		status.Reason = err.Error()
		return status, nil
	}
	status.Supported = true
	vms, err := c.List(ctx)
	if err != nil {
		return status, err
	}
	for _, vm := range vms {
		if vm.State != "stopped" || !isGoldenGateDonorDirectory(vm.Dir) {
			continue
		}
		detail, err := c.Show(ctx, vm.Name)
		if err != nil {
			return status, err
		}
		if isGoldenGateDonorKind(detail.Kind) && !detail.HasInstaller && detail.Network {
			status.StoppedDonorVMs = append(status.StoppedDonorVMs, vm.Name)
		}
	}
	slices.Sort(status.StoppedDonorVMs)
	return status, nil
}

func isGoldenGateDonorDirectory(dir string) bool {
	if dir == "" || reims.HasLockedOpenCore(dir) || reims.HasSuspendState(dir) {
		return false
	}
	release := strings.ToLower(readVMMacOS(dir))
	switch release {
	case "goldengate", "golden gate", "golden-gate", "26b131",
		"sequoia", "sonoma", "ventura", "monterey", "bigsur", "big sur", "big-sur", "catalina", "mojave":
		return false
	}
	major, _, _ := strings.Cut(release, ".")
	version, err := strconv.Atoi(major)
	return err != nil || version == 26
}

func isGoldenGateDonorKind(kind string) bool {
	normalized := strings.ToLower(strings.TrimSpace(kind))
	if normalized == "" {
		return true
	}
	if strings.Contains(normalized, "arm64") || strings.Contains(normalized, "aarch64") || strings.Contains(normalized, "vmapple") {
		return false
	}
	return strings.Contains(normalized, "x86-64") || strings.Contains(normalized, "x86_64") || strings.Contains(normalized, "q35")
}

func checkGoldenGateRuntime(ctx context.Context, c *reims.Client, active *rt.Installed) error {
	manifest := active.Manifest
	commit, revision, _ := strings.Cut(manifest.Commit, "-p")
	level, _ := strconv.Atoi(revision)
	const baseline = "3731afd"
	const baselineFull = "3731afd9b13416a24f74ec27a90b3913aef2dcc0"
	knownBaseline := (commit == baseline || commit == baselineFull) &&
		(manifest.FullCommit == "" || manifest.FullCommit == baselineFull)
	// Commit hashes do not encode order. Other runtime families can declare
	// the Golden Gate capability explicitly.
	if (knownBaseline && level < 4) || !knownBaseline &&
		(strings.HasPrefix(commit, "c953356") || strings.HasPrefix(manifest.FullCommit, "c953356") ||
			!slices.Contains(manifest.EffectiveCapabilities(), "goldengate-26b131")) {
		return fmt.Errorf("Golden Gate requires Reims runtime 3731afd-p4 or newer with Golden Gate support (active: %s)", active.Commit)
	}
	cmd := exec.CommandContext(ctx, c.Binary, "create", "--help")
	hideSubprocessWindow(cmd)
	cmd.Env = c.Env
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("probe reims-ctl create: %w", err)
	}
	if !slices.Contains(strings.Fields(string(out)), "--opencore") {
		return errors.New("the active Reims runtime does not support create --opencore")
	}
	compiler := "reims-vgpu-compile"
	if runtime.GOOS == "windows" {
		compiler += ".exe"
	}
	compiler = filepath.Join(filepath.Dir(active.QemuPath()), compiler)
	if stat, err := os.Stat(compiler); err != nil || !stat.Mode().IsRegular() {
		return fmt.Errorf("the active Reims runtime is missing %s", filepath.Base(compiler))
	}
	cmd = exec.CommandContext(ctx, active.QemuPath(), "-device", "help")
	hideSubprocessWindow(cmd)
	cmd.Env = c.Env
	out, err = cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("probe Reims QEMU devices: %w", err)
	}
	if !bytes.Contains(out, []byte(`"reims-graphics-pci"`)) {
		return errors.New("the active Reims runtime does not provide reims-graphics-pci")
	}
	return nil
}

func goldenGatePrebuilt(cfg *config.Config) (string, error) {
	base := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "prebuilt")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	candidates := []string{base}
	for _, entry := range entries {
		if entry.IsDir() {
			candidates = append(candidates, filepath.Join(base, entry.Name()))
		}
	}
	for _, dir := range candidates {
		if goldengate.CheckHostPrereqs(goldengate.HostPrereqs{
			RuntimeActive: true, InjectReimsGPU: true, PrebuiltKextsDir: dir,
		}) == nil {
			return dir, nil
		}
	}
	return "", nil
}

func (a *App) InspectGoldenGateIPSW(path string) (*goldengate.IPSWInfo, error) {
	if path == "" {
		cfg := a.goldenGateConfig()
		path = filepath.Join(cfg.XDGCacheDir(), "goldengate", "UniversalMac_27.2.1_26B131_Restore.ipsw")
	}
	return goldengate.InspectIPSW(path)
}

func (a *App) ImportGoldenGateVM(opts goldengate.ImportOptions) (*goldengate.BuildResult, error) {
	cfg := a.goldenGateConfig()
	if err := validateGoldenGateHardware(&cfg, opts.CPUs, opts.Memory, opts.Resolution, opts.GPU); err != nil {
		return nil, err
	}
	opts.Dir = goldenGateTargetDir(&cfg, opts.Name, opts.Dir)
	if err := validateGoldenGateImport(opts); err != nil {
		return nil, err
	}
	return a.runGoldenGateVM(&cfg, opts.Name, opts.Dir, "vm-import-goldengate", opts.Start,
		func(ctx context.Context, job *goldenGateJob) (goldengate.ImportOptions, error) {
			job.progress(goldengate.StepPrepare, 0, "Preparing Golden Gate disk and OpenCore")
			return opts, nil
		})
}

func validateGoldenGateImport(opts goldengate.ImportOptions) error {
	// The optional EFI tree supplies the files for injection. The image, when
	// supplied, also provides the OVMF pair used by the rebuilt image.
	if opts.OpenCorePath != "" && opts.EFIDir != "" {
		if err := goldengate.ValidateEFITree(opts.EFIDir); err != nil {
			return err
		}
		opts.EFIDir = ""
	}
	return goldengate.ValidateImportOptions(opts)
}

func (a *App) BuildGoldenGateVM(opts goldengate.BuildOptions) (*goldengate.BuildResult, error) {
	cfg := a.goldenGateConfig()
	if err := validateGoldenGateHardware(&cfg, opts.CPUs, opts.Memory, opts.Resolution, opts.GPU); err != nil {
		return nil, err
	}
	opts.Dir = goldenGateTargetDir(&cfg, opts.Name, opts.Dir)
	cache := filepath.Join(cfg.XDGCacheDir(), "goldengate")
	if opts.DiskSize == "" {
		opts.DiskSize = fmt.Sprintf("%dG", goldengate.MinTargetDiskGiB)
	}
	if opts.WorkDir == "" {
		opts.WorkDir = cfg.TempDir()
	}
	manifest := goldengate.DefaultManifest()
	for _, asset := range manifest.SystemAssets {
		if asset.ID == "kdk" && opts.KDKPath == "" {
			opts.KDKPath = filepath.Join(cache, asset.Name)
		}
		if asset.ID == "restore-ipsw" && opts.IPSWPath == "" && !opts.DownloadIPSW {
			opts.IPSWPath = filepath.Join(cache, asset.Name)
		}
	}
	if err := goldengate.ValidateBuildOptions(opts); err != nil {
		return nil, err
	}
	return a.runGoldenGateVM(&cfg, opts.Name, opts.Dir, "vm-build-goldengate", opts.Start,
		func(ctx context.Context, job *goldenGateJob) (goldengate.ImportOptions, error) {
			return a.assembleGoldenGate(ctx, job, opts, cache, manifest)
		})
}

func validateGoldenGateHardware(cfg *config.Config, cpus int, memory, resolution, gpu string) error {
	if cpus == 0 {
		cpus = 1 // Zero omits --cpus and lets reims-ctl choose its default.
	}
	opts := reims.CreateOpts{Name: "goldengate", CPUs: cpus, Memory: memory, Resolution: resolution, GPU: gpu}
	if issues := reims.ValidateCreateLocalized(opts, host.Inspect(cfg.DataRoot), cfg.Locale); len(issues) != 0 {
		return errors.New(issues[0].Message)
	}
	return nil
}

func goldenGateTargetDir(cfg *config.Config, name, dir string) string {
	if dir != "" {
		return dir
	}
	return filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", name)
}

type goldenGateJob struct {
	cfg      *config.Config
	active   *rt.Installed
	client   *reims.Client
	writer   io.Writer
	progress func(goldengate.BuildStep, int, string)
	cleanup  *goldengate.CleanupStack
}

func (a *App) runGoldenGateVM(cfg *config.Config, name, dir, kind string, start bool,
	prepare func(context.Context, *goldenGateJob) (goldengate.ImportOptions, error),
) (result *goldengate.BuildResult, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	active, err := rt.ResolveActive(cfg)
	if err != nil {
		return nil, err
	}
	c := reims.NewClient(cfg, *active)
	ctx, cancel := context.WithCancel(a.goldenGateContext())
	defer cancel()
	if err := checkGoldenGateRuntime(ctx, c, active); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.TempDir(), 0o755); err != nil {
		return nil, err
	}
	release, err := reims.LockVMOperation(cfg.TempDir())
	if err != nil {
		return nil, err
	}
	defer release()
	vms, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, vm := range vms {
		if strings.EqualFold(vm.Name, name) || strings.EqualFold(filepath.Clean(vm.Dir), dir) {
			return nil, fmt.Errorf("VM name or directory already in use: %s (%s)", name, dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("target VM directory is not empty: %s", dir)
	}
	existingDir := err == nil

	id, w, finish := a.ctlTaskWriterWithCancel(kind, name, cancel)
	if a.goldenGate.log != nil {
		w = io.MultiWriter(w, vmstart.LineWriter(a.goldenGate.log))
	}
	progress := func(step goldengate.BuildStep, percent int, message string) {
		tasks.update(id, installer.Update{Kind: installer.KindProgress, Step: string(step), Percent: float64(percent), Message: message})
		if a.goldenGate.log != nil && message != "" {
			a.goldenGate.log(message)
		}
	}
	var cleanup goldengate.CleanupStack
	defer func() { finish(err) }()
	defer func() { err = errors.Join(err, cleanup.Rollback()) }()
	job := &goldenGateJob{cfg: cfg, active: active, client: c, writer: w, progress: progress, cleanup: &cleanup}
	opts, err := prepare(ctx, job)
	if err != nil {
		return nil, err
	}
	opts.Dir = dir
	var registration goldengate.CleanupStack
	defer func() { err = errors.Join(err, registration.Rollback()) }()
	result, err = job.register(ctx, opts, existingDir, &registration)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cleanup.Rollback(); err != nil {
		return nil, err
	}
	// Start is a separate operation once the VM has been registered durably.
	registration.Commit()
	progress(goldengate.StepComplete, 100, "Golden Gate VM registered")
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	if start {
		startVM := a.goldenGate.start
		if startVM == nil {
			startVM = a.StartVM
		}
		if startErr := startVM(name); startErr != nil {
			result.StartError = startErr.Error()
			message := "Automatic start failed after registering the Golden Gate VM: " + result.StartError
			a.emitLog(name, message)
			if a.goldenGate.log != nil {
				a.goldenGate.log(message)
			}
		}
	}
	return result, nil
}

func (j *goldenGateJob) register(ctx context.Context, opts goldengate.ImportOptions, existingDir bool, registration *goldengate.CleanupStack) (*goldengate.BuildResult, error) {
	if opts.InjectReimsGPU && opts.EFIDir == "" {
		return nil, errors.New("--inject-reims-gpu requires the EFI directory used by the VM")
	}
	disk, err := filepath.Abs(opts.DiskPath)
	if err != nil {
		return nil, err
	}
	openCore := opts.OpenCorePath
	var preparedEFI string
	useEFITree := opts.EFIDir != "" && (openCore == "" || opts.InjectReimsGPU)
	if useEFITree || reims.NeedsDiskConversion(disk) {
		stage, err := j.newStage(filepath.Dir(opts.Dir))
		if err != nil {
			return nil, err
		}
		if useEFITree {
			efi := filepath.Join(stage, "boot")
			if err := os.CopyFS(filepath.Join(efi, "EFI"), os.DirFS(filepath.Join(opts.EFIDir, "EFI"))); err != nil {
				return nil, err
			}
			if opts.InjectReimsGPU {
				prebuilt, err := goldenGatePrebuilt(j.cfg)
				if err != nil {
					return nil, err
				}
				if prebuilt == "" {
					return nil, errors.New("the prebuilt Reims GPU kexts are missing")
				}
				if err := goldengate.StageReimsKextsToEFI(efi, prebuilt); err != nil {
					return nil, err
				}
			}
			if err := goldengate.EnsureAPFSConfigInEFI(efi); err != nil {
				return nil, err
			}
			openCore, err = j.makeOpenCore(ctx, stage, efi, openCore)
			if err != nil {
				return nil, err
			}
			preparedEFI = efi
		}
		if reims.NeedsDiskConversion(disk) {
			converted := filepath.Join(stage, "target.qcow2")
			if err := reims.ConvertDiskToQCOW2(ctx, j.active.QemuImgPath(), j.client.Env, disk, converted, j.writer, j.writer); err != nil {
				return nil, err
			}
			disk = converted
		}
	}
	openCore, err = filepath.Abs(openCore)
	if err != nil {
		return nil, err
	}
	create := reims.CreateOpts{
		Name: opts.Name, Dir: opts.Dir, SourceMode: "disk", Disk: disk, DiskMode: "copy", OpenCore: openCore,
		CPUs: opts.CPUs, Memory: opts.Memory, Resolution: opts.Resolution, GPU: opts.GPU,
	}
	if preparedEFI != "" && !opts.InjectReimsGPU {
		create.Graphics = "vmware-svga"
	}
	j.progress(goldengate.StepPrepare, 95, "Registering the Golden Gate VM")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Let reims-ctl finish its directory claim and registry transaction.
	// Once it returns success, cancellation can delete the VM we registered.
	if err := j.client.Create(context.WithoutCancel(ctx), create, j.writer, j.writer); err != nil {
		return nil, fmt.Errorf("create Golden Gate VM: %w", err)
	}
	registration.Push(func() error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return j.deleteVM(cleanupCtx, opts, existingDir)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := reims.WriteCustomOpenCoreMeta(opts.Dir, reims.CustomOpenCoreMeta{
		Schema: 1, Kind: "goldengate-" + goldengate.DefaultBuild, Build: goldengate.DefaultBuild, LockedOpenCore: true,
		ReimsKextsInjected: opts.InjectReimsGPU, DonorVM: opts.DonorVM, SourceIPSW: opts.SourceIPSW,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return nil, err
	}
	if err := writeVMMacOS(opts.Dir, goldengate.DefaultMacOSVersion); err != nil {
		return nil, err
	}
	var efiPath string
	if preparedEFI != "" {
		efiPath = filepath.Join(opts.Dir, ".reims-go-efi")
		if err := os.CopyFS(efiPath, os.DirFS(preparedEFI)); err != nil {
			return nil, err
		}
	}
	if settings, ok := reims.PostCreateSetOpts(create); ok {
		if err := j.client.Set(ctx, settings, j.writer, j.writer); err != nil {
			return nil, fmt.Errorf("apply Golden Gate VM settings: %w", err)
		}
	}
	detail, err := j.client.Show(ctx, opts.Name)
	if err != nil {
		return nil, err
	}
	return &goldengate.BuildResult{
		Name: opts.Name, Dir: opts.Dir, DiskPath: resolveVMDiskPath(detail), OpenCorePath: opencore.ResolveOpenCorePath(opts.Dir), EFIPath: efiPath,
	}, nil
}

func (j *goldenGateJob) deleteVM(ctx context.Context, opts goldengate.ImportOptions, existingDir bool) error {
	if err := j.client.Delete(ctx, opts.Name, false, j.writer, j.writer); err != nil {
		return err
	}
	if existingDir {
		return os.Mkdir(opts.Dir, 0o755)
	}
	return nil
}

func (j *goldenGateJob) newStage(parent string) (string, error) {
	parent, err := filepath.Abs(parent)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, "goldengate-")
	if err != nil {
		return "", err
	}
	j.cleanup.Push(func() error { return os.RemoveAll(dir) })
	return dir, nil
}

func (j *goldenGateJob) makeOpenCore(ctx context.Context, stage, efi, source string) (string, error) {
	path := filepath.Join(stage, "opencore.qcow2")
	if source == "" {
		// Generate the runtime's matching OVMF code and fresh variables.
		if err := runGoldenGateCommand(ctx, stage, j.client.Env, j.writer, j.active.ReimsUtilPath(), "opencore", "-o", filepath.Join(stage, "template.img")); err != nil {
			return "", err
		}
	} else {
		for _, name := range []string{"OVMF_CODE.fd", "OVMF_VARS.fd"} {
			data, err := os.ReadFile(filepath.Join(filepath.Dir(source), name))
			if err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(stage, name), data, 0o644); err != nil {
				return "", err
			}
		}
	}
	raw := filepath.Join(stage, "efi.img")
	if err := runGoldenGateCommand(ctx, stage, j.client.Env, j.writer, j.active.QemuImgPath(),
		"convert", "-O", "raw", "fat:"+filepath.ToSlash(efi), raw); err != nil {
		return "", err
	}
	file, err := os.OpenFile(raw, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	// QEMU's virtual FAT disk has an MBR partition. Mark it as the EFI
	// system partition so OVMF finds the removable-media boot path.
	_, writeErr := file.WriteAt([]byte{0xef}, 446+4)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	if err := reims.ConvertDiskToQCOW2(ctx, j.active.QemuImgPath(), j.client.Env, raw, path, j.writer, j.writer); err != nil {
		return "", err
	}
	return path, nil
}

func runGoldenGateCommand(ctx context.Context, dir string, env []string, w io.Writer, exe string, argv ...string) error {
	cmd := exec.CommandContext(ctx, exe, argv...)
	hideSubprocessWindow(cmd)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, w, w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", filepath.Base(exe), argv[0], errors.Join(ctx.Err(), err))
	}
	return nil
}

type goldenGateSession struct {
	dir, exe, sshUser, script, qmpSocket string
	port                                 int
	args, env                            []string
	bridge                               *goldengate.LoopbackBridge
	writer                               io.Writer
}

func (a *App) assembleGoldenGate(ctx context.Context, j *goldenGateJob, opts goldengate.BuildOptions, cache string, manifest goldengate.Manifest) (out goldengate.ImportOptions, err error) {
	donor, release, err := vmstart.LockVM(ctx, j.client, opts.DonorVM)
	if err != nil {
		return out, err
	}
	defer release()
	if donor.State != "stopped" || a.isVMRunning(ctx, j.client, opts.DonorVM, donor) ||
		!isGoldenGateDonorDirectory(donor.Directory) || !isGoldenGateDonorKind(donor.Kind) {
		return out, fmt.Errorf("donor %q must be a stopped x86-64 Tahoe VM", opts.DonorVM)
	}
	if donor.HasInstaller || !donor.Network {
		return out, fmt.Errorf("donor %q must have networking enabled and its installer ejected", opts.DonorVM)
	}
	if opts.InjectReimsGPU {
		prebuilt, err := goldenGatePrebuilt(j.cfg)
		if err != nil {
			return out, err
		}
		if prebuilt == "" {
			return out, errors.New("the prebuilt Reims GPU kexts are missing")
		}
	}
	sshUser := opts.SSHUser
	if sshUser == "" {
		user, err := os.ReadFile(filepath.Join(donor.Directory, sshUserFileName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, fmt.Errorf("read saved SSH login user for donor %q: %w", opts.DonorVM, err)
		}
		sshUser = strings.TrimSpace(string(user))
	}
	if sshUser == "" {
		return out, fmt.Errorf("set the SSH login user for donor %q or pass --ssh-user", opts.DonorVM)
	}
	if !safeSSHUserRe.MatchString(sshUser) {
		return out, fmt.Errorf("invalid SSH login user for donor %q", opts.DonorVM)
	}
	files, err := j.buildInputs(ctx, opts, cache, manifest)
	if err != nil {
		return out, err
	}
	sessionDir, err := j.newStage(opts.WorkDir)
	if err != nil {
		return out, err
	}
	targetDir, err := j.newStage(filepath.Dir(opts.Dir))
	if err != nil {
		return out, err
	}
	target := filepath.Join(targetDir, "target.qcow2")
	size := strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(opts.DiskSize)), "G"))
	j.progress(goldengate.StepPrepare, 25, "Creating the independent Golden Gate target disk")
	if err := runGoldenGateCommand(ctx, sessionDir, j.client.Env, j.writer, j.active.QemuImgPath(), "create", "-f", "qcow2", target, size+"G"); err != nil {
		return out, err
	}
	vars, err := reims.PrepareDonorTempOVMFVars(donor.Directory, sessionDir)
	if err != nil {
		return out, err
	}
	cmd := exec.CommandContext(ctx, j.client.Binary, "command", opts.DonorVM)
	hideSubprocessWindow(cmd)
	cmd.Env = j.client.Env
	cmd.Stderr = j.writer
	command, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("read donor QEMU command: %w", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return out, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return out, err
	}
	socket, err := reims.DonorQMPSocketPath(sessionDir)
	if err != nil {
		return out, err
	}
	j.cleanup.Push(func() error {
		if err := os.Remove(socket); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	exe, args, overrides, unsetEnv, err := reims.BuildDonorSessionCommand(string(command), reims.DonorSessionOpts{
		SessionDir: sessionDir, QMPSocketPath: socket, TempOVMFVarsPath: vars, TargetDiskPath: target, SSHHostPort: port,
	})
	if err != nil {
		return out, err
	}
	// Both QEMU's snapshot overlays and its explicit output paths live in the session.
	env := reims.ApplyEnvChanges(
		append(slices.Clone(j.client.Env), "TMPDIR="+sessionDir, "TEMP="+sessionDir, "TMP="+sessionDir),
		overrides, unsetEnv,
	)
	archive := filepath.Join(sessionDir, "EFI.tar.gz")
	restoreBySHA256 := make(map[string]string)
	for _, asset := range manifest.SystemAssets {
		if asset.ID == "restore-ipsw" {
			restoreBySHA256[asset.SHA256] = files[asset.ID]
		}
	}
	bridge, err := goldengate.StartLoopbackBridge(goldengate.BridgeOptions{
		Files: files, FilesBySHA256: restoreBySHA256, EFIDestPath: archive,
		OnProgress: func(event goldengate.ProgressEvent) {
			j.progress(event.Step, event.Percent, event.Message)
		},
	})
	if err != nil {
		return out, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, bridge.Close(closeCtx))
	}()
	var releaseAssets []string
	for _, key := range slices.Sorted(maps.Keys(files)) {
		if name, ok := strings.CutPrefix(key, goldengate.ReleaseAssetKeyPrefix); ok {
			releaseAssets = append(releaseAssets, name)
		}
	}
	script := fmt.Sprintf("set -eo pipefail\ntarget=$(find_target %s)\n", size)
	script = goldenGateFindTarget + script + "set -- \"$target\" \"$HOME\"\n" +
		goldengate.BuildGuestAssemblyScript(bridge.GuestURL(), bridge.Token, opts, releaseAssets...)
	assemble := a.goldenGate.assemble
	if assemble == nil {
		assemble = runGoldenGateSession
	}
	j.progress(goldengate.StepAssemble, 30, "Starting the isolated donor session")
	if err := assemble(ctx, goldenGateSession{
		dir: sessionDir, exe: exe, args: args, env: env, sshUser: sshUser, port: port,
		script: script, qmpSocket: socket, bridge: bridge, writer: j.writer,
	}); err != nil {
		return out, err
	}
	select {
	case <-bridge.Uploaded:
	default:
		return out, errors.New("donor assembly completed without uploading the EFI")
	}
	efi := filepath.Join(sessionDir, "boot")
	if err := extractGoldenGateEFI(archive, efi); err != nil {
		return out, err
	}
	if err := goldengate.ValidateEFITree(efi); err != nil {
		return out, err
	}
	return goldengate.ImportOptions{
		Name: opts.Name, DiskPath: target, EFIDir: efi,
		CPUs: opts.CPUs, Memory: opts.Memory, Resolution: opts.Resolution, GPU: opts.GPU,
		InjectReimsGPU: opts.InjectReimsGPU, DonorVM: opts.DonorVM, SourceIPSW: files["restore-ipsw"],
	}, nil
}

func (j *goldenGateJob) buildInputs(ctx context.Context, opts goldengate.BuildOptions, cache string, manifest goldengate.Manifest) (map[string]string, error) {
	files := map[string]string{
		"kdk":          opts.KDKPath,
		"restore-ipsw": opts.IPSWPath,
	}
	if opts.ReleaseManifestPath != "" {
		files["hao-release"] = opts.ReleaseManifestPath
		if !opts.AllowUnsignedRelease && opts.ReleaseSignaturePath != "" {
			files["hao-release-signature"] = opts.ReleaseSignaturePath
		}
		for _, key := range []string{"hao-release", "hao-release-signature"} {
			if file := files[key]; file != "" {
				if st, err := os.Stat(file); err != nil {
					return nil, fmt.Errorf("open %s: %w", key, err)
				} else if !st.Mode().IsRegular() {
					return nil, fmt.Errorf("%s must be a regular file: %s", key, file)
				}
			}
		}
		dir, err := filepath.Abs(filepath.Dir(opts.ReleaseManifestPath))
		if err != nil {
			return nil, err
		}
		var signatureName string
		if opts.ReleaseSignaturePath != "" {
			signature, err := filepath.Abs(opts.ReleaseSignaturePath)
			if err != nil {
				return nil, err
			}
			if relative, err := filepath.Rel(dir, signature); err == nil {
				signatureName = relative
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read release assets directory: %w", err)
		}
		manifestName := filepath.Base(opts.ReleaseManifestPath)
		for _, entry := range entries {
			name := entry.Name()
			if name == manifestName || name == manifestName+".sig" || name == signatureName {
				continue
			}
			if entry.Type().IsRegular() {
				files[goldengate.ReleaseAssetKeyPrefix+name] = filepath.Join(dir, name)
			}
		}
	} else {
		var missing []string
		for _, input := range []struct{ key, name string }{
			{"kernel_repair_efi.tar", "kernel_repair_efi.tar"},
			{"kernel_repair_binding.tar", "kernel_repair_binding.tar"},
			{"intel_commpage_abi.hpp", "intel_commpage_abi.hpp"},
			{"psp_2.0.5", goldengate.PatcherSupportPkgFilename},
		} {
			file := filepath.Join(cache, "source-inputs", input.name)
			info, err := os.Stat(file)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err != nil || !info.Mode().IsRegular() {
				missing = append(missing, file)
				continue
			}
			files[input.key] = file
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("missing required Golden Gate source inputs: %s", strings.Join(missing, ", "))
		}
	}
	for _, asset := range manifest.SystemAssets {
		if asset.ID != "kdk" {
			continue
		}
		kdk, err := filepath.Abs(opts.KDKPath)
		if err != nil {
			return nil, err
		}
		digest, err := fetch.FileSHA256(kdk)
		if err != nil {
			return nil, fmt.Errorf("provide a valid local %s KDK: %w", goldengate.DefaultDonorBuild, err)
		}
		if !strings.EqualFold(digest, asset.SHA256) {
			err := fmt.Errorf("provide a valid local %s KDK: SHA-256 mismatch for %s", goldengate.DefaultDonorBuild, opts.KDKPath)
			if relative, relErr := filepath.Rel(filepath.Join(cache, asset.Name), kdk); relErr == nil && relative == "." {
				return nil, errors.Join(err, os.Remove(kdk))
			}
			return nil, err
		}
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, err
	}
	for _, asset := range slices.Concat(manifest.Assets, manifest.SystemAssets) {
		switch asset.ID {
		case "restore-ipsw":
			if !opts.DownloadIPSW && filepath.Clean(opts.IPSWPath) != filepath.Join(cache, path.Base(asset.URL)) {
				continue
			}
		case "hao-patcher", "hao-runtime", "ipsw":
		case "opencore", "lilu", "cryptexfixup", "virtualsmc", "hfsplus", "tahoe-installer":
			if opts.ReleaseManifestPath != "" {
				continue
			}
		default:
			continue
		}
		dest := filepath.Join(cache, path.Base(asset.URL))
		files[asset.ID] = dest
		if _, err := os.Stat(dest); err == nil {
			if asset.SHA256 == "" {
				continue
			}
			digest, err := fetch.FileSHA256(dest)
			if err != nil {
				return nil, fmt.Errorf("check cached %s: %w", asset.Name, err)
			}
			if strings.EqualFold(digest, asset.SHA256) {
				continue
			}
			if err := os.Remove(dest); err != nil {
				return nil, fmt.Errorf("remove corrupt cached %s: %w", asset.Name, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		j.progress(goldengate.StepDownload, 0, "Downloading "+asset.Name)
		if err := goldengate.DownloadFile(ctx, nil, asset.URL, dest, asset.SHA256, func(written, total int64) {
			if total > 0 {
				j.progress(goldengate.StepDownload, int(float64(written)*100/float64(total)), "")
			}
		}); err != nil {
			return nil, fmt.Errorf("download %s: %w", asset.Name, err)
		}
	}
	info, err := goldengate.InspectIPSW(files["restore-ipsw"])
	if err != nil {
		return nil, err
	}
	if !info.Supported {
		return nil, errors.New(info.Reason)
	}
	return files, nil
}

// The new SATA disk is the only blank internal physical disk of the requested size.
const goldenGateFindTarget = `find_target() {
    python3.14 - "$1" <<'PY'
import plistlib
import subprocess
import sys
listing = plistlib.loads(subprocess.check_output(["/usr/sbin/diskutil", "list", "-plist", "internal", "physical"]))
size = int(sys.argv[1]) * (1 << 30)
targets = [d["DeviceIdentifier"] for d in listing["AllDisksAndPartitions"]
           if d["Size"] == size and not d.get("Partitions") and not d.get("Content")]
if len(targets) != 1:
    sys.exit("Expected one blank internal Golden Gate target disk of the requested size")
print(targets[0])
PY
}
`

func runGoldenGateSession(ctx context.Context, session goldenGateSession) error {
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var outputMu sync.Mutex
	output := vmstart.LineWriter(func(line string) {
		outputMu.Lock()
		defer outputMu.Unlock()
		fmt.Fprintln(session.writer, line)
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	vm := exec.Command(session.exe, session.args...)
	hideSubprocessWindow(vm)
	vm.Dir, vm.Env, vm.Stdout, vm.Stderr = session.dir, session.env, output, output
	if err := vm.Start(); err != nil {
		return fmt.Errorf("start donor QEMU: %w", err)
	}
	done := make(chan struct{})
	var vmErr error
	go func() {
		vmErr = vm.Wait()
		close(done)
		stop()
	}()
	defer func() {
		select {
		case <-done:
			return
		default:
		}
		quitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if quitGoldenGateQEMU(quitCtx, session.qmpSocket) == nil {
			select {
			case <-done:
				return
			case <-quitCtx.Done():
			}
		}
		_ = vm.Process.Kill()
		<-done
	}()

	bootCtx, cancelBoot := context.WithTimeout(runCtx, 5*time.Minute)
	if err := waitGoldenGateSSH(bootCtx, session.port); err != nil {
		cancelBoot()
		select {
		case <-done:
			return fmt.Errorf("donor QEMU exited before SSH became ready: %w", errors.Join(ctx.Err(), vmErr, err))
		default:
			return fmt.Errorf("wait for donor SSH: %w", err)
		}
	}
	cancelBoot()
	ssh := exec.CommandContext(runCtx, "ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=known_hosts", "-p", strconv.Itoa(session.port), "-l", session.sshUser,
		"127.0.0.1", "/bin/bash -s")
	hideSubprocessWindow(ssh)
	ssh.Dir, ssh.Stdin, ssh.Stdout, ssh.Stderr = session.dir, strings.NewReader(session.script), output, output
	if err := ssh.Run(); err != nil {
		return fmt.Errorf("assemble Golden Gate in donor: %w", errors.Join(ctx.Err(), err))
	}
	quitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := quitGoldenGateQEMU(quitCtx, session.qmpSocket); err != nil {
		return fmt.Errorf("close donor QEMU after assembly: %w", err)
	}
	select {
	case <-done:
		return vmErr
	case <-quitCtx.Done():
		return fmt.Errorf("wait for donor QEMU exit: %w", quitCtx.Err())
	}
}

func quitGoldenGateQEMU(ctx context.Context, socket string) error {
	conn, err := qmp.Dial(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	err = conn.ExecuteWithTimeout("quit", nil, remaining)
	if err != nil && (errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || err.Error() == "QMP quit: connection closed") {
		return nil
	}
	return err
}

func waitGoldenGateSSH(ctx context.Context, port int) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				return errors.Join(err, conn.Close())
			}
			banner, err := bufio.NewReader(conn).ReadSlice('\n')
			closeErr := conn.Close()
			if closeErr != nil {
				return closeErr
			}
			if err == nil && bytes.HasPrefix(banner, []byte("SSH-")) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func extractGoldenGateEFI(archive, dir string) (err error) {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	gz, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gz.Close()) }()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	reader := tar.NewReader(gz)
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, gz)
			return err
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !fs.ValidPath(name) || (name != "EFI" && !strings.HasPrefix(name, "EFI/")) {
			return fmt.Errorf("invalid path in uploaded EFI: %q", header.Name)
		}
		rel, err := filepath.Localize(name)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, rel)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += header.Size
			if total > 256<<20 {
				return errors.New("extracted EFI exceeds 256 MiB")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, reader)
			if err := errors.Join(copyErr, out.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported file type in uploaded EFI: %q", header.Name)
		}
	}
}
