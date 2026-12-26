package app

import (
	"context"

	"github.com/Nwflower/reims-go/internal/host"
	imagesvc "github.com/Nwflower/reims-go/internal/service/image"
)

// RevealARMImage opens the data folder with the downloaded ARM restore image selected.
func (a *App) RevealARMImage() error { return imagesvc.RevealARMImage(a.runtimeConfig().DataRoot) }

// DownloadARMImage fetches the pinned ARM restore image from Apple into the user data folder.
func (a *App) DownloadARMImage() (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	cfg := a.runtimeConfig()
	if err := cfg.EnsureDirs(); err != nil {
		return "", err
	}
	a.ensureTaskEmitter()
	ctx, cancel := context.WithCancel(a.baseCtx())
	run, id, owned := a.tasks.installers.reserveOrFind("arm-ipsw", imagesvc.ARMImageBuild, "installer-download", func(initialPhase string) string {
		return a.tasks.mgr.startWithInstaller("installer-download", "macOS 27.2.1 · ARM64", "", "arm-ipsw", imagesvc.ARMImageBuild, initialPhase, cancel)
	})
	if !owned {
		cancel()
		return id, nil
	}
	go func() {
		defer cancel()
		path, err := imagesvc.DownloadARMImage(ctx, cfg.ImagesDir(), func(done, total int64) {
			update := host.Update{Kind: host.KindProgress, Done: done, Total: total, Percent: percent(done, total)}
			a.tasks.mgr.update(id, update)
			run.Publish(update)
		})
		a.tasks.installers.completeImage(run, path, err)
		a.tasks.mgr.finish(id, path, err)
	}()
	return id, nil
}
