package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/installer"
	"github.com/Nwflower/reims-go/internal/networkbridge"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/opencore"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) createVMFlow(opts reims.CreateOpts) (err error) {
	defer func() {
		var coded *i18n.CodedError
		if errors.As(err, &coded) && strings.HasPrefix(coded.Code, "E_NETWORK_") {
			err = networkmsg.Localize(err, a.locale())
		}
	}()
	if issues := a.ValidateCreate(opts); len(issues) > 0 {
		return fmt.Errorf("%s", issues[0].Message)
	}
	if opts.NetworkMode != "" {
		enabled := opts.NetworkMode != "off"
		opts.Network = &enabled
	}
	if opts.NetworkMode == "bridge" {
		opts.SSHPort = 0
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
	if opts.NetworkMode == "bridge" {
		report, err := networkbridge.Inspect(ctx, "", 0)
		if err != nil {
			return err
		}
		if _, _, err := selectPacketUplink(report, opts.UplinkGUID, false); err != nil {
			return err
		}
		states, err := a.networkStates(ctx, c, report)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(states, func(vm networkVMState) bool { return vm.Detail.Name == opts.Name }) {
			states = append(states, networkVMState{Detail: reims.VMDetail{Name: opts.Name, NetworkMode: "nat", State: "stopped"}})
		}
		plan, err := planVMNetwork(states, report, opts.Name, "bridge", opts.UplinkGUID)
		if err != nil {
			return err
		}
		journal, err := a.readNetworkMigration()
		if err != nil {
			return err
		}
		if plan.MigrationRequired || (journal != nil && journal.Phase != "committed") {
			if err := requireNetworkMigrationStopped(states); err != nil {
				return err
			}
		}
		if plan.Backend == "packet" {
			if err := a.ensureNpcap(ctx, c); err != nil {
				return err
			}
		}
	}
	taskID, w, finishTask := a.ctlTaskWriterWithCancel("vm-create", opts.Name, cancel)
	a.emitLog(opts.Name, "Creating VM "+opts.Name+"...")

	existingVMs, _ := c.List(ctx)
	if removed, rerr := reims.CleanAbortedCreateDir(cfgCopy.XDGDataDir(), opts, existingVMs); rerr != nil {
		a.emitLog(opts.Name, "Warning: could not clean unfinished VM directory: "+rerr.Error())
	} else if removed != "" {
		a.emitLog(opts.Name, "Removed unfinished directory from an earlier interrupted create: "+removed)
	}

	// Ensure any requested macOS installer is downloaded via installer.Client
	// before invoking reims-ctl create, so the Installers page, sidebar, and
	// concurrent downloads share live byte progress, queueing and deduplication.
	// reims-ctl create checks the same shared installers directory and reuses
	// the completed image without downloading again.
	if dlKind, dlVersion := createInstallerTarget(opts); dlKind != "" {
		ic := installer.NewClient(&cfgCopy, *active)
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
					a.emitLog(opts.Name, "Create canceled.")
					return context.Canceled
				}
				finishTask(derr)
				a.emitLog(opts.Name, "Create error: "+derr.Error())
				return derr
			}
			if res != nil && res.Image != "" {
				a.emitLog(opts.Name, "Installer ready: "+res.Image)
			}
		}
	}

	// Pre-fetch OcBinaryData with an idle-read timeout so slow GitHub links do
	// not trigger reims-util's 180s HTTP-200 truncate-and-restart loop.
	if installer.ShouldPrefetchOcBinaryData(active.Manifest.UtilCommit, active.Manifest.UtilVersion) {
		loggedPrefetch := false
		perr := installer.EnsureCachedAsset(ctx, cfgCopy.XDGCacheDir(), installer.OcBinaryDataAsset, nil, func(u installer.Update) {
			if !loggedPrefetch && u.Kind == installer.KindStep {
				loggedPrefetch = true
				a.emitLog(opts.Name, opts.Name+": "+u.Message)
			}
			tasks.update(taskID, u)
		})
		if perr != nil {
			if errors.Is(perr, context.Canceled) || ctx.Err() != nil {
				finishTask(context.Canceled)
				a.emitLog(opts.Name, "Create canceled.")
				return context.Canceled
			}
			a.emitLog(opts.Name, "Pre-fetch OpenCore resources skipped (reims-ctl will retry): "+perr.Error())
		}
	}

	// Convert VMDK / RAW disks into qcow2 before invoking reims-ctl create.
	var convertedTmp string
	if opts.Disk != "" && reims.NeedsDiskConversion(opts.Disk) {
		convertedTmp = filepath.Join(cfgCopy.TempDir(), fmt.Sprintf("import-%s-%d.qcow2", opts.Name, time.Now().Unix()))
		defer os.Remove(convertedTmp)
		a.emitLog(opts.Name, fmt.Sprintf("Converting %s to qcow2 via qemu-img...", filepath.Base(opts.Disk)))
		env := rt.BuildChildEnv(&cfgCopy, *active)
		if cerr := reims.ConvertDiskToQCOW2(ctx, active.QemuImgPath(), env, opts.Disk, convertedTmp, w, w); cerr != nil {
			if ctx.Err() != nil {
				cerr = context.Canceled
			}
			finishTask(cerr)
			if errors.Is(cerr, context.Canceled) {
				a.emitLog(opts.Name, "Create canceled.")
			} else {
				a.emitLog(opts.Name, "Disk conversion error: "+cerr.Error())
			}
			return cerr
		}
		opts.Disk = convertedTmp
		opts.DiskMode = "copy"
	}

	err = c.Create(ctx, opts, w, w)
	if err != nil {
		if ctx.Err() != nil {
			err = context.Canceled
		}
		finishTask(err)
		if errors.Is(err, context.Canceled) {
			a.emitLog(opts.Name, "Create canceled.")
		} else {
			a.emitLog(opts.Name, "Create error: "+err.Error())
		}
		return err
	}
	if postSet, ok := reims.PostCreateSetOpts(opts); ok {
		var parts []string
		if postSet.DiskController != "" {
			parts = append(parts, "disk="+strings.ToUpper(postSet.DiskController))
		}
		if postSet.Capture != nil && !*postSet.Capture {
			parts = append(parts, "capture=off")
		}
		a.emitLog(opts.Name, fmt.Sprintf("Applying VM defaults for %s (%s)...", opts.Name, strings.Join(parts, ", ")))
		if serr := c.Set(ctx, postSet, w, w); serr != nil {
			a.emitLog(opts.Name, fmt.Sprintf("Warning: could not apply post-create defaults (%s): %v", strings.Join(parts, ", "), serr))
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
		a.emitLog(opts.Name, fmt.Sprintf("Warning: could not record macOS release (%s): %v", release, werr))
	}
	if guestLang != "" {
		prep, lerr := a.prep(opts.Name)
		if lerr == nil {
			lerr = prep.ApplyGuestLang(ctx, vmDir, guestLang, false)
		}
		if lerr != nil {
			a.emitLog(opts.Name, fmt.Sprintf("Warning: could not apply macOS language (%s): %v", guestLang, lerr))
		}
	}
	if opts.NetworkMode == "bridge" {
		if _, networkErr := a.ApplyVMNetwork(opts.Name, "bridge", opts.UplinkGUID); networkErr != nil {
			finishTask(networkErr)
			a.emitLog(opts.Name, networkmsg.Text(a.locale(), "log.create_bridge_failed")+" "+networkmsg.Localize(networkErr, a.locale()).Error())
			if a.ctx != nil {
				wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
			}
			return networkErr
		}
	}
	finishTask(nil)
	a.emitLog(opts.Name, "VM "+opts.Name+" ready.")
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	if startAfterCreate {
		return a.StartVM(opts.Name)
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
