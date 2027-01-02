package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func (a *App) ListPhysicalInstallDisks() ([]host.RawDiskCandidate, error) {
	if a.usesFyRunMacOS() {
		return []host.RawDiskCandidate{}, nil
	}
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	return c.PhysicalInstallDisks()
}

func (a *App) createVMFlow(opts reims.CreateOpts, connectedDisplays func() []host.DisplayInfo) (err error) {
	createCtx, releaseCreate, err := a.beginVMCreate()
	if err != nil {
		return err
	}
	defer releaseCreate()
	defer func() {
		var coded *i18n.CodedError
		if errors.As(err, &coded) && strings.HasPrefix(coded.Code, "E_NETWORK_") {
			err = networkmsg.Localize(err, a.locale())
		}
	}()
	if err := a.requireMacOSEnabled(); err != nil {
		return err
	}
	if issues := a.validateCreate(createCtx, opts); len(issues) > 0 {
		return fmt.Errorf("%s", issues[0].Message)
	}
	if opts.NetworkMode != "" {
		enabled := opts.NetworkMode != "off"
		opts.Network = &enabled
	}
	if opts.NetworkMode == "bridge" {
		opts.SSHPort = 0
	}
	cfgCopy := a.runtimeConfig()
	drv := a.driverFor(driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID})
	active, err := macOSDriverRuntime(&cfgCopy, drv)
	if err != nil {
		return err
	}
	native := active.Kind == rt.FyRunKind
	if !native && !active.Manifest.HasCapability("win32-native-aio") {
		loc := i18n.EffectiveLocale(cfgCopy.Locale)
		if dcache := strings.TrimSpace(opts.DiskCache); dcache != "" && !strings.EqualFold(dcache, "default") {
			return errors.New(i18n.T(loc, "validate.disk_cache_requires_runtime"))
		}
		if reims.IsWindowsRawDevicePath(opts.Disk) {
			return errors.New(i18n.T(loc, "validate.raw_disk_requires_runtime"))
		}
	}
	var c *reims.Client
	if native {
		if drv = macosdriver.OrNew(drv, a.runtimeConfig); drv.RuntimeKind() != rt.FyRunKind {
			return errors.New("FyRun macOS driver is unavailable")
		}
		if host.IsWindowsRawDevicePath(opts.Disk) || opts.PhysicalDiskID != "" || strings.EqualFold(filepath.Ext(opts.Disk), ".vmdk") {
			return errors.New("FyRun macOS imports require a raw image or QCOW2 disk")
		}
		// Check imports before downloading media. The driver converts only copies
		// inside its staging directory and preserves in-place raw images.
		if opts.Disk != "" {
			path, err := filepath.Abs(opts.Disk)
			if err != nil {
				return err
			}
			if _, err := (fyrun.ImgClient{Exe: active.ControlPath()}).Info(createCtx, path); err != nil {
				return err
			}
		}
		if opts.GuestLang == "" && opts.SourceMode != "disk" {
			opts.GuestLang = opencore.DefaultGuestLang(cfgCopy.Locale)
		}
	} else {
		c = reims.NewClient(&cfgCopy, *active)
	}
	if !native && (host.IsWindowsWholeDiskPath(opts.Disk) || opts.PhysicalDiskID != "") {
		if err := c.VerifyInstallDisk(opts.Disk, opts.PhysicalDiskID); err != nil {
			return err
		}
	}
	// Defer to StartVM for the standard memory, QMP and WHPX checks.
	startAfterCreate := opts.Start
	opts.Start = false
	targetDir := reims.ResolveCreateTargetDir(cfgCopy.XDGDataDir(), opts)
	targetLock, err := vmsvc.LockCreateTarget(targetDir, reims.ErrVMOperationBusy)
	if err != nil {
		return err
	}
	defer targetLock.Close()

	ctx, cancel := context.WithCancel(createCtx)
	defer cancel()
	taskID, w, finishTask := a.ctlTaskWriter("vm-create", opts.Name, cancel)
	if opts.NetworkMode == "bridge" {
		a.tasks.mgr.update(taskID, installer.Update{Kind: installer.KindStep, Message: networkmsg.Text(a.locale(), "log.create_network_prepare"), Percent: -1})
	}
	var netClient networkControlClient
	if c != nil {
		netClient = c
	}
	if err := a.prepareCreateNetwork(ctx, netClient, opts); err != nil {
		finishTask(err)
		return err
	}
	a.emitVMLog(opts.Name, "Creating VM "+opts.Name+"...")

	// Share verified media and progress with the Installers page.
	if dlKind, dlVersion := createInstallerTarget(opts); dlKind != "" {
		ic := installer.NewClient(&cfgCopy)
		ic.Downloader = a.activeDownloader
		cached, _ := ic.ListCached()
		if a.tasks.installers.hasActive(dlKind, dlVersion) || !hasCompleteCachedInstaller(cached, dlKind, dlVersion) {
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
				opts.Installer = res.Image
				a.emitVMLog(opts.Name, "Installer ready: "+res.Image)
			}
		}
	}

	// Fetch pinned boot assets through netproxy for system roots, proxy settings and mirrors.
	log := func(line string) { a.emitVMLog(opts.Name, line) }
	if err := vmsvc.PrefetchBootAssets(ctx, !native && installer.ShouldPrefetchBootAssets(active.Manifest.UtilCommit, active.Manifest.UtilVersion), func() error {
		lastStep := ""
		return installer.EnsureCachedAssets(ctx, cfgCopy.XDGCacheDir(), installer.PinnedBootAssets, nil, func(u installer.Update) {
			if u.Kind == installer.KindStep && u.Message != "" && u.Message != lastStep {
				lastStep = u.Message
				a.emitVMLog(opts.Name, opts.Name+": "+u.Message)
			}
			a.tasks.mgr.update(taskID, u)
		})
	}, log); err != nil {
		finishTask(err)
		if errors.Is(err, context.Canceled) {
			log("Create canceled.")
		} else {
			log("Create error: " + err.Error())
		}
		return err
	}

	if !native && opts.Disk != "" && reims.NeedsDiskConversion(opts.Disk) {
		convertedTmp := filepath.Join(cfgCopy.TempDir(), fmt.Sprintf("import-%s-%d.qcow2", opts.Name, time.Now().Unix()))
		defer os.Remove(convertedTmp)
		log(fmt.Sprintf("Converting %s to qcow2...", filepath.Base(opts.Disk)))
		env := rt.BuildChildEnv(&cfgCopy, *active)
		cerr := reims.ConvertDiskToQCOW2(ctx, active.QemuImgPath(), env, opts.Disk, convertedTmp, w, w)
		if cerr != nil {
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

	creation := vmsvc.MacOSCreate{
		Target: targetDir, Release: opts.MacOS, FromDisk: opts.SourceMode == "disk" || (opts.SourceMode == "" && opts.Disk != "" && !host.IsWindowsWholeDiskPath(opts.Disk)),
		Graphics: opts.Graphics, AutoResolution: opts.AutoResolution, Borderless: opts.Borderless,
		FixedMode: active.Manifest.HasCapability("display-fixed-mode"), Displays: connectedDisplays,
		WriteRelease: reims.WriteReleaseRecord, Log: log,
	}
	opts.Resolution = creation.Resolution(opts.Resolution)
	if err = vmsvc.CheckCreateTarget(targetDir); err == nil {
		if native {
			opts.Dir = targetDir
			request := driver.CreateRequest{DriverID: drv.ID(), Name: opts.Name, Dir: targetDir}
			var raw []byte
			if raw, err = json.Marshal(opts); err == nil {
				err = json.Unmarshal(raw, &request.Options)
			}
			if err == nil {
				err = drv.Create(ctx, request, w, w)
			}
		} else {
			err = c.Create(ctx, opts, w, w)
		}
	}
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
	dir := targetDir
	if !native {
		det, _ := c.Show(ctx, opts.Name)
		dir = det.Directory
	}
	createdDir, err := creation.Record(dir)
	if err != nil {
		finishTask(err)
		return err
	}
	if !native {
		if postSet, ok := reims.PostCreateSetOptsWithCapture(opts, c.AllowsSetCapture()); ok {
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
		if guestLang != "" {
			prep, lerr := a.prep(opts.Name)
			if lerr == nil {
				lerr = prep.ApplyGuestLang(ctx, createdDir, guestLang, false)
			}
			if lerr != nil {
				a.emitVMLog(opts.Name, fmt.Sprintf("Warning: could not apply macOS language (%s): %v", guestLang, lerr))
			}
		}
		if opts.NetworkMode == "bridge" {
			if _, networkErr := a.applyVMNetwork(ctx, opts.Name, "bridge", opts.UplinkGUID); networkErr != nil {
				err = networkmsg.Error("create_bridge_pending", networkErr, "name", opts.Name)
				finishTask(err)
				a.emitVMLog(opts.Name, networkmsg.Text(a.locale(), "log.create_bridge_failed")+" "+networkmsg.Localize(networkErr, a.locale()).Error())
				a.wakePoll()
				a.emitStateChangedScope("vm")
				return err
			}
		}
	}
	finishTask(nil)
	a.emitVMLog(opts.Name, "VM "+opts.Name+" ready.")
	a.wakePoll()
	a.emitStateChangedScope("vm")
	if startAfterCreate && ctx.Err() == nil {
		return a.StartVM(driver.BuiltinReimsMacOSDriverID, opts.Name)
	}
	return nil
}

func createInstallerTarget(opts reims.CreateOpts) (kind, version string) {
	if opts.SourceMode == "disk" || opts.SourceMode == "installer" || strings.TrimSpace(opts.Installer) != "" ||
		(strings.TrimSpace(opts.Disk) != "" && !host.IsWindowsWholeDiskPath(opts.Disk)) {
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

// 在分配磁盘前准备依赖，真正应用时仍重新检查出口。
func (a *App) prepareCreateNetwork(ctx context.Context, c networkControlClient, opts reims.CreateOpts) error {
	if opts.NetworkMode != "bridge" {
		return nil
	}
	if err := packetbridge.Available(); err != nil {
		return err
	}
	if !a.npcapPluginEnabled() {
		return networkmsg.Error("plugin_disabled", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	adapters, err := packetbridge.ListAdapters(ctx)
	if err != nil {
		return err
	}
	selected, err := selectPacketUplink(adapters, opts.UplinkGUID)
	if err != nil {
		return err
	}
	if err := a.ensureNpcap(ctx, c); err != nil {
		return err
	}
	if err := packetbridge.CheckAdapter(selected.GUID, selected.Index); err != nil {
		return err
	}
	return ctx.Err()
}

// ProvisionRequest carries user-supplied first-boot macOS provisioning options.
// Password is only used in memory to derive SALTED-SHA512-PBKDF2 ShadowHashData
// and is never written to disk, vm.toml, or logs.
type ProvisionRequest struct {
	FullName          string `json:"full_name"`
	AccountName       string `json:"account_name"`
	Password          string `json:"password"`
	Appearance        string `json:"appearance,omitempty"`
	SLAAccepted       bool   `json:"sla_accepted"`
	InstallGuestTools *bool  `json:"install_guest_tools,omitempty"`
}

// PrepareVMProvision builds the per-VM read-only REIMSPROV image inside the
// macOS VM directory so offline installation creates the local admin account
// (hash-only), skips Setup Assistant & Keyboard Setup Assistant, and optionally
// stages Guest Tools for first login.
func (a *App) PrepareVMProvision(name string, req ProvisionRequest) error {
	end, err := a.beginVMStart()
	if err != nil {
		return err
	}
	defer end()
	password := req.Password
	req.Password = ""
	defer func() { password = "" }()

	if err := a.requireMacOSEnabled(); err != nil {
		return err
	}
	ctx := a.baseCtx()
	unlockGT := a.lockGuestToolsVM(name)
	defer unlockGT()
	var det reims.VMDetail
	if a.usesFyRunMacOS() {
		cfg := a.runtimeConfig()
		dir, unlock, err := lockFyRunVM(cfg.DataRoot, name)
		if err != nil {
			return err
		}
		defer unlock()
		det.Name, det.Directory, det.State = name, dir, "stopped"
	} else {
		c, err := a.client()
		if err != nil {
			return err
		}
		unlockReg, err := c.LockDeleteRegistry(ctx)
		if err != nil {
			return err
		}
		defer unlockReg()
		det, err = c.Show(ctx, name)
		if err != nil {
			return err
		}
	}
	if err := vmsvc.CheckProvisionTarget(det.Name, det.Directory, det.State, installer.HasProvisionImage); err != nil {
		return err
	}
	req.Password = password
	return a.prepareVMProvisionForDirLocked(det.Name, det.Directory, req)
}

func (a *App) hasVMProvisionDir(vmDir string) bool {
	return installer.HasProvisionImage(vmDir)
}

func (a *App) hasProvisionReadyMarker(vmDir string) bool {
	return installer.HasProvisionReadyMarker(vmDir)
}

func (a *App) writeProvisionReadyMarker(vmDir string) {
	installer.WriteProvisionReadyMarker(vmDir)
}

func (a *App) prepareVMProvisionForDir(vmName, vmDir string, req ProvisionRequest) error {
	unlock := a.lockGuestToolsVM(vmName)
	defer unlock()
	return a.prepareVMProvisionForDirLocked(vmName, vmDir, req)
}

func (a *App) prepareVMProvisionForDirLocked(vmName, vmDir string, req ProvisionRequest) error {
	password := req.Password
	req.Password = ""
	defer func() { password = "" }()

	cfg := installer.ProvisionConfig{
		FullName:    req.FullName,
		AccountName: req.AccountName,
		Password:    password,
		Appearance:  req.Appearance,
		SLAAccepted: req.SLAAccepted,
	}
	choice := guestChoice(a, vmName)
	_, err := vmsvc.PrepareProvision(vmsvc.ProvisionOptions{
		Dir: vmDir, Name: vmName, SharedDir: a.vmSharedDir(vmName),
		InstallTools: req.InstallGuestTools != nil && *req.InstallGuestTools && (choice == nil || *choice),
		Validate:     func() error { return installer.ValidateProvisionConfig(&cfg) },
		Bridge:       a.ensureGuestToolsBridge,
		Register: func(srv *guesttools.Server, gtCfg guesttools.VMConfig) {
			validated, _ := a.validatedShareConfig(gtCfg)
			a.setGuestPeer(&validated, vmDir)
			srv.RegisterVM(validated)
		},
		Log:   func(line string) { a.emitVMLog(vmName, line) },
		Build: func() (string, error) { return installer.BuildProvisionDiskImage(vmDir, cfg) },
	}, &cfg.GuestTools)
	if err != nil {
		return err
	}
	a.emitVMLog(vmName, "Prepared offline macOS provisioning disk (REIMSPROV) for "+vmName+".")
	a.emitStateChangedScope("vm")
	return nil
}

// CreatePlan is the unified recommended configuration returned by App.GetCreatePlan.
type CreatePlan = reims.CreatePlan

func listRegisteredReimsVMNames(dataRoot string) []string {
	if strings.TrimSpace(dataRoot) == "" {
		return nil
	}
	regVMs, err := reims.ListRegisteredVMs(dataRoot)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(regVMs))
	for _, vm := range regVMs {
		if n := strings.TrimSpace(vm.Name); n != "" {
			names = append(names, n)
		}
	}
	return names
}
