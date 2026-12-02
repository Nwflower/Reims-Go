package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/goldengate"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) createVMFlow(opts reims.CreateOpts) error {
	if err := a.requireMacOSEnabled(); err != nil {
		return err
	}
	if issues := a.ValidateCreate(opts); len(issues) > 0 {
		return fmt.Errorf("%s", issues[0].Message)
	}
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return err
	}
	c := reims.NewClient(&cfgCopy, *active)

	// Always defer starting to StartVM so commit-memory checks, Win10 cold-reboot
	// QMP wiring, and Win11 WHPX nested-virt fallback apply uniformly.
	startAfterCreate := opts.Start
	opts.Start = false

	ctx, cancel := context.WithCancel(a.baseCtx())
	defer cancel()
	taskID, w, finishTask := a.ctlTaskWriterWithCancel("vm-create", opts.Name, cancel)
	a.emitVMLog(opts.Name, "Creating VM "+opts.Name+"...")

	existingVMs, _ := c.List(ctx)
	if removed, rerr := reims.CleanAbortedCreateDir(cfgCopy.XDGDataDir(), opts, existingVMs); rerr != nil {
		a.emitVMLog(opts.Name, "Warning: could not clean unfinished VM directory: "+rerr.Error())
	} else if removed != "" {
		a.emitVMLog(opts.Name, "Removed unfinished directory from an earlier interrupted create: "+removed)
	}

	// Ensure any requested macOS installer is downloaded via installer.Client
	// before invoking reims-ctl create, so the Installers page, sidebar, and
	// concurrent downloads share live byte progress, queueing and deduplication.
	// reims-ctl create checks the same shared installers directory and reuses
	// the completed image without downloading again.
	if dlKind, dlVersion := createInstallerTarget(opts); dlKind != "" {
		ic := installer.NewClient(&cfgCopy, *active)
		ic.Downloader = a.activeDownloader
		cached, _ := ic.ListCached()
		if installerDownloads.hasActive(dlKind, dlVersion) || !hasCompleteCachedInstaller(cached, dlKind, dlVersion) {
			res, derr := a.ensureInstallerForTask(ctx, taskID, "vm-create", opts.Name, dlKind, dlVersion, func(dlCtx context.Context, onUpdate func(installer.Update)) (*installer.Result, error) {
				if dlKind == "offline" {
					return ic.DownloadOffline(dlCtx, dlVersion, onUpdate)
				}
				return ic.DownloadOnline(dlCtx, dlVersion, onUpdate)
			})
			if derr != nil {
				if errors.Is(derr, context.Canceled) || ctx.Err() != nil {
					finishTask(context.Canceled)
					a.emitVMLog(opts.Name, "Create canceled.")
					return context.Canceled
				}
				finishTask(derr)
				a.emitVMLog(opts.Name, "Create error: "+derr.Error())
				return derr
			}
			if res != nil && res.Image != "" {
				a.emitVMLog(opts.Name, "Installer ready: "+res.Image)
			}
		}
	}

	// Pre-fetch OcBinaryData with an idle-read timeout so slow GitHub links do
	// not trigger reims-util's 180s HTTP-200 truncate-and-restart loop.
	if opts.OpenCore == "" && installer.ShouldPrefetchOcBinaryData(active.Manifest.UtilCommit, active.Manifest.UtilVersion) {
		loggedPrefetch := false
		perr := installer.EnsureCachedAsset(ctx, cfgCopy.XDGCacheDir(), installer.OcBinaryDataAsset, nil, func(u installer.Update) {
			if !loggedPrefetch && u.Kind == installer.KindStep {
				loggedPrefetch = true
				a.emitVMLog(opts.Name, opts.Name+": "+u.Message)
			}
			tasks.update(taskID, u)
		})
		if perr != nil {
			if errors.Is(perr, context.Canceled) || ctx.Err() != nil {
				finishTask(context.Canceled)
				a.emitVMLog(opts.Name, "Create canceled.")
				return context.Canceled
			}
			a.emitVMLog(opts.Name, "Pre-fetch OpenCore resources skipped (reims-ctl will retry): "+perr.Error())
		}
	}

	// Convert VMDK / RAW disks into qcow2 before invoking reims-ctl create.
	var convertedTmp string
	if opts.Disk != "" && reims.NeedsDiskConversion(opts.Disk) {
		convertedTmp = filepath.Join(cfgCopy.TempDir(), fmt.Sprintf("import-%s-%d.qcow2", opts.Name, time.Now().Unix()))
		defer os.Remove(convertedTmp)
		a.emitVMLog(opts.Name, fmt.Sprintf("Converting %s to qcow2 via qemu-img...", filepath.Base(opts.Disk)))
		env := rt.BuildChildEnv(&cfgCopy, *active)
		if cerr := reims.ConvertDiskToQCOW2(ctx, active.QemuImgPath(), env, opts.Disk, convertedTmp, w, w); cerr != nil {
			if ctx.Err() != nil {
				cerr = context.Canceled
			}
			finishTask(cerr)
			if errors.Is(cerr, context.Canceled) {
				a.emitVMLog(opts.Name, "Create canceled.")
			} else {
				a.emitVMLog(opts.Name, "Disk conversion error: "+cerr.Error())
			}
			return cerr
		}
		opts.Disk = convertedTmp
		opts.DiskMode = "copy"
	}

	err = c.CreateWithCustomOpenCore(ctx, opts, w, w)
	if err != nil {
		if ctx.Err() != nil {
			err = context.Canceled
		}
		finishTask(err)
		if errors.Is(err, context.Canceled) {
			a.emitVMLog(opts.Name, "Create canceled.")
		} else {
			a.emitVMLog(opts.Name, "Create error: "+err.Error())
		}
		return err
	}
	createdDir := strings.TrimSpace(opts.Dir)
	if det, serr := c.Show(ctx, opts.Name); serr == nil && det.Directory != "" {
		createdDir = det.Directory
	}
	if createdDir == "" {
		createdDir = filepath.Join(cfgCopy.XDGDataDir(), "reims-ctl", "vms", opts.Name)
	}
	if err := driver.WriteOwnerDriver(createdDir, driver.BuiltinReimsMacOSDriverID); err != nil {
		finishTask(err)
		return fmt.Errorf("record VM driver ownership: %w", err)
	}
	if postSet, ok := reims.PostCreateSetOpts(opts); ok {
		var parts []string
		if postSet.DiskController != "" {
			parts = append(parts, "disk="+strings.ToUpper(postSet.DiskController))
		}
		if postSet.Capture != nil && !*postSet.Capture {
			parts = append(parts, "capture=off")
		}
		a.emitVMLog(opts.Name, fmt.Sprintf("Applying VM defaults for %s (%s)...", opts.Name, strings.Join(parts, ", ")))
		if serr := c.Set(ctx, postSet, w, w); serr != nil {
			a.emitVMLog(opts.Name, fmt.Sprintf("Warning: could not apply post-create defaults (%s): %v", strings.Join(parts, ", "), serr))
		}
	}
	guestLang := strings.TrimSpace(opts.GuestLang)
	if guestLang == "" && opts.SourceMode != "disk" {
		guestLang = opencore.DefaultGuestLang(cfgCopy.Locale)
	}
	release := ""
	if opts.SourceMode != "disk" {
		release = strings.TrimSpace(opts.MacOS)
	}
	vmDir := ""
	if guestLang != "" || release != "" {
		vmDir = strings.TrimSpace(opts.Dir)
		if d, serr := c.Show(ctx, opts.Name); serr == nil && d.Directory != "" {
			vmDir = d.Directory
		} else if vmDir == "" {
			vmDir = filepath.Join(cfgCopy.XDGDataDir(), "reims-ctl", "vms", opts.Name)
		}
	}
	if werr := writeVMMacOS(vmDir, release); werr != nil {
		a.emitVMLog(opts.Name, fmt.Sprintf("Warning: could not record macOS release (%s): %v", release, werr))
	}
	if guestLang != "" {
		prep, lerr := a.prep(opts.Name)
		if lerr == nil {
			lerr = prep.ApplyGuestLang(ctx, vmDir, guestLang, false)
		}
		if lerr != nil {
			a.emitVMLog(opts.Name, fmt.Sprintf("Warning: could not apply macOS language (%s): %v", guestLang, lerr))
		}
	}
	finishTask(nil)
	a.emitVMLog(opts.Name, "VM "+opts.Name+" ready.")
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	if startAfterCreate {
		return a.StartVMWithDriver(driver.BuiltinReimsMacOSDriverID, opts.Name)
	}
	return nil
}

func createInstallerTarget(opts reims.CreateOpts) (kind, version string) {
	if strings.TrimSpace(opts.Disk) != "" || strings.TrimSpace(opts.Installer) != "" {
		return "", ""
	}
	if opts.SourceMode == "disk" || opts.SourceMode == "installer" {
		return "", ""
	}
	v := strings.TrimSpace(opts.MacOS)
	if v == "" {
		return "", ""
	}
	if opts.Offline || opts.SourceMode == "offline" {
		return "offline", v
	}
	return "online", v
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

func (a *App) ImportGoldenGateVM(opts goldengate.ImportOptions) (*goldengate.BuildResult, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return nil, err
	}
	if err := a.requireMacOSEnabled(); err != nil {
		return nil, err
	}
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
	if err := a.requireWritableDataRoot(); err != nil {
		return nil, err
	}
	if err := a.requireMacOSEnabled(); err != nil {
		return nil, err
	}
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
		a.wakePoll()
		a.emitLifecycleStateChanged()
	}
	if start {
		startVM := a.goldenGate.start
		if startVM == nil {
			startVM = func(name string) error {
				return a.StartVMWithDriver(driver.BuiltinReimsMacOSDriverID, name)
			}
		}
		if startErr := startVM(name); startErr != nil {
			result.StartError = startErr.Error()
			message := "Automatic start failed after registering the Golden Gate VM: " + result.StartError
			a.emitVMLog(name, message)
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
	if err := driver.WriteOwnerDriver(opts.Dir, driver.BuiltinReimsMacOSDriverID); err != nil {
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

func (a *App) assembleGoldenGate(ctx context.Context, j *goldenGateJob, opts goldengate.BuildOptions, cache string, manifest goldengate.Manifest) (out goldengate.ImportOptions, err error) {
	donor, release, err := startprep.LockVM(ctx, j.client, opts.DonorVM)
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
	if a.goldenGate.assemble == nil || a.goldenGate.lookPath != nil {
		lookPath := a.goldenGate.lookPath
		if lookPath == nil {
			lookPath = exec.LookPath
		}
		if _, err := lookPath("ssh"); err != nil {
			return out, fmt.Errorf("OpenSSH client (ssh) was not found in PATH; install OpenSSH Client before building Golden Gate: %w", err)
		}
	}
	sizeGiB := goldengate.DiskSizeGiB(opts.DiskSize)
	if sizeGiB < goldengate.MinTargetDiskGiB {
		return out, fmt.Errorf("target disk size must be at least %dG", goldengate.MinTargetDiskGiB)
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
	size := strconv.FormatInt(sizeGiB, 10)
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
