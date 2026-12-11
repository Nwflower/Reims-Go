package app

// Wails bindings for querying, downloading, and deleting cached macOS offline installers.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	imagesvc "github.com/Nwflower/reims-go/internal/service/image"
)

const builtinMacOSImageSourceID = "builtin.images.macos"

func storageBreakdownDirs(cfg config.Config) (vmsDir, installersDir, imagesDir string) {
	if guest.UsesAppleVirtualization() {
		return guest.AppleVMRoot(cfg.DataRoot), installer.RestoreDir(&cfg), ""
	}
	return filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms"), installer.Dir(&cfg), cfg.ImagesDir()
}

type builtinMacOSImageProvider struct{ a *App }

func (p builtinMacOSImageProvider) ID() string { return builtinMacOSImageSourceID }

func (p builtinMacOSImageProvider) ListReleases(context.Context) ([]imagesvc.Release, error) {
	items, err := p.a.ListOfflineReleases()
	if err != nil {
		return nil, err
	}
	out := make([]imagesvc.Release, len(items))
	for i, it := range items {
		out[i] = imagesvc.Release{
			ProviderID: builtinMacOSImageSourceID,
			ID:         imagesvc.QualifiedID(builtinMacOSImageSourceID, it.Version),
			Title:      it.Title,
			Version:    it.Version,
			SizeBytes:  it.Size,
		}
	}
	return out, nil
}

func (p builtinMacOSImageProvider) ListCached(context.Context) ([]imagesvc.CachedItem, error) {
	items, err := p.a.ListInstallers()
	if err != nil {
		return nil, err
	}
	out := make([]imagesvc.CachedItem, len(items))
	for i, it := range items {
		out[i] = imagesvc.CachedItem{Kind: it.Kind, Version: it.Version, Title: it.Title, Partial: it.Partial}
	}
	return out, nil
}

func (p builtinMacOSImageProvider) DeleteCached(ctx context.Context, name string) error {
	if guest.UsesAppleVirtualization() {
		p.a.selectionMu.Lock()
		defer p.a.selectionMu.Unlock()
		if err := p.a.requireWritableDataRoot(); err != nil {
			return err
		}
		if p.a.tasks.mgr.hasRunningRestore() {
			return errors.New("cannot delete a restore image while a macOS installation is running")
		}
		cfg := p.a.runtimeConfig()
		return (installer.RestoreCache{Dir: installer.RestoreDir(&cfg)}).Delete(ctx, name)
	}
	c, err := p.a.installerClient()
	if err != nil {
		return err
	}
	if err := c.DeleteCached(ctx, name, nil); err != nil {
		return err
	}
	p.a.emitLog("installer", "Deleted "+name)
	return nil
}

func (p builtinMacOSImageProvider) Download(ctx context.Context, version string, onUpdate func(host.Update)) (string, error) {
	c, err := p.a.installerClient()
	if err != nil {
		return "", err
	}
	res, err := c.DownloadOffline(ctx, version, onUpdate)
	if err != nil {
		return "", err
	}
	return res.Image, nil
}

func (a *App) imageSourceRegistry() *imagesvc.SourceRegistry {
	reg := &imagesvc.SourceRegistry{}
	_ = reg.Register(builtinMacOSImageProvider{a: a})
	return reg
}

func (a *App) installerClient() (*installer.Client, error) {
	cfg := a.runtimeConfig()
	active, err := rt.ResolveActive(&cfg)
	if err != nil {
		return nil, err
	}
	c := installer.NewClient(&cfg, *active)
	c.Downloader = a.activeDownloader
	return c, nil
}

// ListOfflineReleases lists the offline installers Apple offers, newest first.
// It reads Apple's catalog (a few seconds, needs the network).
func (a *App) ListOfflineReleases() ([]installer.Release, error) {
	if guest.UsesAppleVirtualization() {
		release, err := a.latestRestoreRelease(a.baseCtx())
		if err != nil {
			return nil, err
		}
		release.URL, release.Digest = "", "" // The UI selects a release, never a CDN URL or checksum.
		return []installer.Release{release}, nil
	}
	c, err := a.installerClient()
	if err != nil {
		return nil, err
	}
	base := a.ctx
	if base == nil {
		base = context.Background()
	}
	return c.ListOffline(base, nil)
}

// DownloadInstaller starts downloading an offline installer in the background
// and returns its task ID. A download already running for the same release
// (whether standalone or driven by VM creation) is returned instead of starting
// another; CancelTask pauses a standalone download.
func (a *App) DownloadInstaller(version string) (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	version = strings.TrimSpace(version)
	if version == "" {
		return "", fmt.Errorf("no version given")
	}
	if guest.UsesAppleVirtualization() {
		return a.startRestoreImageDownload(version)
	}
	c, err := a.installerClient()
	if err != nil {
		return "", err
	}
	return a.startInstallerDownload("offline", version, func(ctx context.Context, update func(installer.Update)) (*installer.Result, error) {
		return c.DownloadOffline(ctx, version, update)
	}), nil
}

func (a *App) startRestoreImageDownload(version string) (string, error) {
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	cfg := a.runtimeConfig()
	cache := installer.RestoreCache{Dir: installer.RestoreDir(&cfg)}
	return a.startInstallerDownload(installer.RestoreKind, version, func(ctx context.Context, update func(installer.Update)) (*installer.Result, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := a.latestRestoreRelease(ctx)
		if err != nil {
			return nil, err
		}
		if release.Version != version {
			return nil, errors.New("the compatible macOS restore image changed; refresh the catalog before downloading")
		}
		return cache.Download(ctx, release, update)
	}), nil
}

func (a *App) latestRestoreRelease(ctx context.Context) (installer.Release, error) {
	release, err := installer.LatestRestore(ctx)
	if err == nil || errors.Is(err, context.Canceled) {
		return release, err
	}
	key := "err.restore_catalog_unavailable"
	if errors.Is(err, applevz.ErrRestoreCatalogUnsupported) {
		key = "err.restore_catalog_unsupported"
	}
	a.emitLog("installer", "Apple restore catalog: "+err.Error())
	return installer.Release{}, i18n.NewCodedError(a.locale(), "E_RESTORE_CATALOG", key, nil, err)
}

func (a *App) startInstallerDownload(kind, version string, download installerDownloadFunc) string {
	a.ensureTaskEmitter()
	base := a.baseCtx()
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	run, id, owned := a.tasks.installers.reserveOrFind(kind, version, "installer-download", func(initialPhase string) string {
		ctx, cancel = context.WithCancel(base)
		return a.tasks.mgr.startWithInstaller("installer-download", version, "", kind, version, initialPhase, cancel)
	})
	if !owned {
		return id
	}
	a.emitLog("installer", "Downloading macOS "+version+" ("+kind+")")
	go func() {
		defer cancel()
		res, err := download(ctx, func(u installer.Update) {
			switch u.Kind {
			case installer.KindStep, installer.KindNote:
				a.emitLog("installer", u.Message)
			}
			a.tasks.mgr.update(id, u)
			run.Publish(u)
		})
		if ctx.Err() != nil && err != nil {
			err = context.Canceled
		}
		a.tasks.installers.complete(run, res, err)
		switch {
		case err == nil:
			a.emitLog("installer", "Installer ready: "+res.Image)
			a.tasks.mgr.finish(id, res.Image, nil)
		case errors.Is(err, context.Canceled):
			a.emitLog("installer", "Download paused; starting it again continues where it stopped")
			a.tasks.mgr.finish(id, "", context.Canceled)
		default:
			a.emitLog("installer", "Download error: "+err.Error())
			a.tasks.mgr.finish(id, "", err)
		}
	}()
	return id
}

// ListInstallers lists the downloaded installers kept for new VMs.
func (a *App) ListInstallers() ([]installer.Cached, error) {
	if guest.UsesAppleVirtualization() {
		if !a.dataRootUsable() {
			return nil, nil
		}
		cfg := a.runtimeConfig()
		return (installer.RestoreCache{Dir: installer.RestoreDir(&cfg)}).List()
	}
	c, err := a.installerClient()
	if err != nil {
		return nil, err
	}
	return c.ListCached()
}

// DeleteInstaller deletes a downloaded installer through its ImageSourceProvider,
// refusing one a VM boots from or one being downloaded.
func (a *App) DeleteInstaller(name string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	prov, itemID, err := a.imageSourceRegistry().Resolve(name, builtinMacOSImageSourceID)
	if err != nil {
		return err
	}
	ctx := a.baseCtx()
	if !guest.UsesAppleVirtualization() {
		ctx = context.Background()
	}
	return prov.DeleteCached(ctx, itemID)
}
