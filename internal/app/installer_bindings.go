package app

// Wails bindings for querying, downloading, and deleting cached macOS offline installers.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	imagesvc "github.com/Nwflower/reims-go/internal/service/image"
)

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
	armHost := host.Platform().HostedIPSW && a.dataRootUsable()
	c, err := a.installerClient()
	if err != nil {
		if armHost && errors.Is(err, rt.ErrNoActiveRuntime) {
			cfg := a.runtimeConfig()
			return appendARMImage(nil, cfg.ImagesDir()), nil
		}
		return nil, err
	}
	items, err := c.ListCached()
	if armHost && err == nil {
		cfg := a.runtimeConfig()
		items = appendARMImage(items, cfg.ImagesDir())
	}
	return items, err
}

func appendARMImage(items []installer.Cached, dir string) []installer.Cached {
	path := filepath.Join(dir, "arm64", imagesvc.ARMImageName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != imagesvc.ARMImageSize {
		return items
	}
	return append(items, installer.Cached{Name: imagesvc.ARMImageName, Path: path, Bytes: info.Size(), Kind: "ipsw", Version: "27.2.1", Build: imagesvc.ARMImageBuild})
}

// DeleteInstaller deletes a downloaded installer through reims-ctl, which
// refuses one a VM boots from or one being downloaded.
func (a *App) DeleteInstaller(name string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	if guest.UsesAppleVirtualization() {
		a.selectionMu.Lock()
		defer a.selectionMu.Unlock()
		if err := a.requireWritableDataRoot(); err != nil {
			return err
		}
		if a.tasks.mgr.hasRunningRestore() {
			return errors.New("cannot delete a restore image while a macOS installation is running")
		}
		cfg := a.runtimeConfig()
		return (installer.RestoreCache{Dir: installer.RestoreDir(&cfg)}).Delete(a.baseCtx(), name)
	}
	c, err := a.installerClient()
	if err != nil {
		return err
	}
	if err := c.DeleteCached(context.Background(), name, nil); err != nil {
		return err
	}
	a.emitLog("installer", "Deleted "+name)
	return nil
}

// SaveInstallerAs saves a downloaded macOS installer or restore image to a
// user-chosen local path. Only entries registered by ListInstallers can be
// exported, so an arbitrary host path cannot be read through this API.
func (a *App) SaveInstallerAs(name, dest string) (string, error) {
	items, err := a.ListInstallers()
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(name)
	var found *installer.Cached
	for i := range items {
		if items[i].Name == key {
			found = &items[i]
			break
		}
	}
	if found == nil {
		return "", fmt.Errorf("未知的 macOS 镜像: %s", name)
	}
	if found.Partial || found.Path == "" {
		return "", fmt.Errorf("镜像尚未下载完成: %s", found.Name)
	}
	target := strings.TrimSpace(dest)
	if target == "" {
		return "", nil
	}
	return a.saveImageAsTask(found.Path, target)
}
