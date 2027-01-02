package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// populateGuestLangDetail fills VMDetail.GuestLang from the VM's persisted
// sidecar preference, falling back to reading prev-lang:kbd directly from its
// OpenCore image so existing VMs accurately reflect their boot/recovery locale.
func (a *App) populateGuestLangDetail(d *reims.VMDetail) {
	if d == nil || d.Directory == "" {
		return
	}
	if saved := opencore.ReadSavedGuestLang(d.Directory); saved != "" {
		d.GuestLang = saved
		return
	}
	if ocPath := opencore.ResolveOpenCorePath(d.Directory); ocPath != "" {
		if lang, err := opencore.ReadImagePrevLang(ocPath); err == nil && lang != "" {
			d.GuestLang = lang
		}
	}
}

// prep returns the shared start/OpenCore helpers (internal/vmstart) for one VM,
// logging to that VM's log panel.
func (a *App) prep(name string) (*startprep.Prep, error) {
	if err := a.requireMacOSEnabled(); err != nil {
		return nil, err
	}
	return startprep.New(a.runtimeConfig(), func(line string) { a.emitVMLog(name, line) })
}

// GetVMSMBIOS reads the VM's OpenCore PlatformInfo > Generic identity
// (SystemProductName, SystemSerialNumber, MLB, SystemUUID, and read-only ROM).
// Values are returned directly to the UI and never written to app or VM logs.
func (a *App) GetVMSMBIOS(name string) (opencore.SMBIOSIdentity, error) {
	if err := a.requireMacOSEnabled(); err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	d, err := a.nativeMacOSDetail(a.baseCtx(), name)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	ocPath := opencore.ResolveOpenCorePath(d.Directory)
	if ocPath == "" {
		return opencore.SMBIOSIdentity{}, fmt.Errorf("VM %s has no OpenCore image", name)
	}
	return opencore.ReadImageSMBIOS(ocPath)
}

// GenerateVMSMBIOS creates a cryptographically random, format-valid Mac SMBIOS
// candidate (Serial, Base-34 checksummed MLB, and UUID v4) for the given model
// (defaulting to iMac20,1) without modifying disk state.
func (a *App) GenerateVMSMBIOS(model string) (opencore.SMBIOSIdentity, error) {
	return opencore.GenerateSMBIOS(model)
}

// ApplyVMSMBIOS writes new SystemSerialNumber, MLB, and SystemUUID values into
// a stopped VM's OpenCore image while keeping ROM untouched so it stays synced
// with the VM's network MAC address.
func (a *App) ApplyVMSMBIOS(name string, id opencore.SMBIOSIdentity) (opencore.SMBIOSIdentity, error) {
	if err := a.requireMacOSEnabled(); err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	release, err := a.beginVMStart()
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	defer release()
	norm, err := opencore.NormalizeAndValidateSMBIOS(id)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	cfgCopy := a.runtimeConfig()
	active, err := macOSRuntime(&cfgCopy)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	ctx := a.baseCtx()
	dir, unlock, err := lockOpenCore(ctx, &cfgCopy, *active, name)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	defer unlock()
	ocPath := opencore.ResolveOpenCorePath(dir)
	if ocPath == "" {
		return opencore.SMBIOSIdentity{}, fmt.Errorf("VM %s has no OpenCore image", name)
	}

	var imageTool string
	var env []string
	if active.Kind != rt.FyRunKind {
		imageTool, env = active.QemuImgPath(), rt.BuildChildEnv(&cfgCopy, *active)
	}
	changed, err := opencore.PatchImageSMBIOS(ctx, ocPath, norm, imageTool, env)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	updated, err := opencore.ReadImageSMBIOS(ocPath)
	if err != nil {
		return opencore.SMBIOSIdentity{}, err
	}
	if changed {
		modelLabel := updated.Model
		if modelLabel == "" {
			modelLabel = "default"
		}
		// Never log Serial, MLB, UUID, or ROM into VM/app logs.
		a.emitVMLog(name, fmt.Sprintf("Updated OpenCore SMBIOS identity (%s)", modelLabel))
		a.emitStateChangedScope("vm")
	}
	return updated, nil
}

// Resolve names only through the current registry. A desktop command may
// never supply a directory or an executable.
func registeredMacOSDir(store registry.Store, name string) (string, error) {
	entries, err := store.ListRegistered()
	if err != nil {
		return "", err
	}
	for _, vm := range entries {
		if vm.Name == name && filepath.IsAbs(vm.Dir) {
			return vm.Dir, nil
		}
	}
	return "", fmt.Errorf("macOS VM %q is not registered", name)
}

func nativeOpenCoreInputs(ctx context.Context, cfg *config.Config) (opencore.UpgradeOptions, error) {
	cache := installer.OpenCoreAssetCache{XDGCacheDir: cfg.XDGCacheDir()}
	files, err := cache.EnsureOpenCoreAssets(ctx)
	if err != nil {
		return opencore.UpgradeOptions{}, err
	}
	return opencore.UpgradeOptions{
		OpenCoreZip: files.OpenCoreZip, BinaryDataZip: files.BinaryDataZip,
		LiluKextPath: files.Kexts.LiluKextDir, VirtualSMCKextPath: files.Kexts.VirtualSMCKextDir,
	}, nil
}

func (h *HostAPIService) PreflightFyRunMigration(name string) (macosdriver.MigrationReport, error) {
	m, dir, err := h.fyRunMigration(name, false)
	if err != nil {
		return macosdriver.MigrationReport{}, err
	}
	return m.Preflight(h.app.baseCtx(), dir)
}

func (h *HostAPIService) fyRunMigration(name string, rollback bool) (macosdriver.FyRunMigrator, string, error) {
	var m macosdriver.FyRunMigrator
	if !fyRunMacOSHost() {
		return m, "", errors.ErrUnsupported
	}
	if err := h.app.requireMacOSEnabled(); err != nil {
		return m, "", err
	}
	cfg := h.app.runtimeConfig()
	if cfg.DataRoot == "" {
		return m, "", errors.New("missing data folder")
	}
	m.Store = registry.Store{Dir: registry.Dir(cfg.DataRoot)}
	dir, err := registeredMacOSDir(m.Store, name)
	if err != nil {
		return m, "", err
	}
	snapshot, err := (fyrun.Manager{}).InspectSuspendState(dir)
	if err != nil {
		return m, "", err
	}
	if snapshot != nil {
		return m, "", registry.ErrSuspended
	}
	if rollback {
		return m, dir, nil
	}
	active, err := macOSRuntime(&cfg)
	if err != nil {
		return m, "", err
	}
	m.FyRunExe = active.ControlPath()
	m.Img = fyrun.ImgClient{Exe: active.ControlPath()}
	m.OpenCore = opencore.ESPAssembler{}
	m.ResolveUpgradeOpts = func(ctx context.Context) (opencore.UpgradeOptions, error) {
		return nativeOpenCoreInputs(ctx, &cfg)
	}
	return m, dir, nil
}

func (h *HostAPIService) MigrateToFyRun(name string, opts macosdriver.MigrateOptions) error {
	return h.changeFyRunMigration(name, &opts)
}

// Rollback restores the pre-migration EFI even if FyRun has been removed.
func (h *HostAPIService) RollbackFyRunMigration(name string) error {
	return h.changeFyRunMigration(name, nil)
}

func (h *HostAPIService) changeFyRunMigration(name string, opts *macosdriver.MigrateOptions) error {
	a := h.app
	release, err := a.beginVMStart()
	if err != nil {
		return err
	}
	defer release()
	m, dir, err := h.fyRunMigration(name, opts == nil)
	if err != nil {
		return err
	}
	if err := m.Guard.FyRun.CheckStopped(dir); err != nil {
		return err
	}
	defer a.emitStateChangedScope("vm")
	defer a.wakePoll()
	if opts == nil {
		return m.Rollback(a.baseCtx(), dir)
	}
	return m.Migrate(a.baseCtx(), dir, *opts)
}

// Use the existing desktop command binding, scoped to the active built-in
// macOS plugin. Never expose disk mutations to sidecar console RPCs.
func (a *App) fyRunCommand(pluginID, command string, args map[string]any) (any, bool, error) {
	if pluginID != guest.ID || (command != "fyrun.preflight" && command != "fyrun.migrate" && command != "fyrun.rollback") {
		return nil, false, nil
	}
	name, ok := args["name"].(string)
	if !ok || name == "" {
		return nil, true, errors.New("VM name is required")
	}
	opts := macosdriver.MigrateOptions{}
	for k, v := range args {
		if k == "name" {
			continue
		}
		b, ok := v.(bool)
		if command != "fyrun.migrate" || !ok {
			return nil, true, fmt.Errorf("invalid migration option %q", k)
		}
		switch k {
		case "discard_legacy_suspend":
			opts.DiscardLegacySuspend = b
		case "upgrade_nvme":
			opts.UpgradeStorageBusNVMe = b
		default:
			return nil, true, fmt.Errorf("unknown migration option %q", k)
		}
	}
	h := a.hostAPISvc()
	switch command {
	case "fyrun.preflight":
		report, err := h.PreflightFyRunMigration(name)
		return report, true, err
	case "fyrun.migrate":
		return nil, true, h.MigrateToFyRun(name, opts)
	default:
		return nil, true, h.RollbackFyRunMigration(name)
	}
}

func lockFyRunVM(root, name string) (string, func(), error) {
	store := registry.Store{Dir: registry.Dir(root)}
	dir, err := registeredMacOSDir(store, name)
	if err != nil {
		return "", nil, err
	}
	release, err := reims.LockVMDirectory(dir)
	if err != nil {
		return "", nil, err
	}
	if current, err := registeredMacOSDir(store, name); err != nil || current != dir || macOSBusy(dir) {
		release()
		return "", nil, fmt.Errorf("stop %s and verify its registration before editing the VM", name)
	}
	return dir, release, nil
}

func lockOpenCore(ctx context.Context, cfg *config.Config, active rt.Installed, name string) (string, func(), error) {
	if active.Kind == rt.FyRunKind {
		return lockFyRunVM(cfg.DataRoot, name)
	}
	c := reims.NewClient(cfg, active)
	d, release, err := startprep.LockVM(ctx, c, name)
	if err != nil {
		return "", nil, err
	}
	if c.IsRunning(ctx, d) || d.State == "suspended" || reims.HasSuspendState(d.Directory) {
		release()
		return "", nil, fmt.Errorf("stop %s and resume or discard any suspend state before editing OpenCore", name)
	}
	return d.Directory, release, nil
}
