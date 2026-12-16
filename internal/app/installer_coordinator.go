package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Nwflower/reims-go/internal/macos/installer"
	imagesvc "github.com/Nwflower/reims-go/internal/service/image"
)

type installerDownloadFunc func(ctx context.Context, onUpdate func(installer.Update)) (*installer.Result, error)

type installerDownloadRun = imagesvc.Run[*installer.Result]

type installerCoordinator struct {
	coord imagesvc.Coordinator[*installer.Result]
}

func (c *installerCoordinator) reserveOrFind(kind, version, ownerKind string, startTask func(initialPhase string) string) (*installerDownloadRun, string, bool) {
	return c.coord.ReserveOrFind(kind, version, ownerKind, startTask)
}

func (c *installerCoordinator) acquireOrJoin(kind, version, taskID, ownerKind string) (*installerDownloadRun, bool) {
	return c.coord.AcquireOrJoin(kind, version, taskID, ownerKind)
}

func (c *installerCoordinator) complete(run *installerDownloadRun, res *installer.Result, err error) {
	c.coord.Complete(run, res, err)
}

func (c *installerCoordinator) completeImage(run *installerDownloadRun, path string, err error) {
	if err != nil {
		c.complete(run, nil, err)
		return
	}
	c.complete(run, &installer.Result{Image: path}, nil)
}

func (c *installerCoordinator) hasActive(kind, version string) bool {
	return c.coord.HasActive(kind, version)
}

// ensureInstallerForTask runs or joins an installer download for an already
// started task (vm-create or recovery-download), mirroring progress into the
// task and clearing its installer phase as soon as the download completes.
func (a *App) ensureInstallerForTask(
	ctx context.Context,
	taskID, ownerKind, logSource, kind, version string,
	download installerDownloadFunc,
) (*installer.Result, error) {
	for {
		run, owned := a.tasks.installers.acquireOrJoin(kind, version, taskID, ownerKind)
		if owned {
			a.tasks.mgr.setInstaller(taskID, kind, version, run.CurrentPhase())
			var (
				res *installer.Result
				err error
			)
			completed := false
			defer func() {
				if !completed {
					a.tasks.installers.complete(run, nil, errors.New("installer download aborted unexpectedly"))
				}
			}()
			res, err = download(ctx, func(u installer.Update) {
				switch u.Kind {
				case installer.KindStep, installer.KindNote:
					a.emitLog(logSource, u.Message)
				}
				a.tasks.mgr.update(taskID, u)
				run.Publish(u)
			})
			if ctx.Err() != nil && err != nil {
				err = context.Canceled
			}
			completed = true
			a.tasks.installers.complete(run, res, err)
			if err == nil {
				a.tasks.mgr.clearInstallerPhase(taskID)
			}
			return res, err
		}

		// Gate live subscriber updates until initial phase & last snapshot are
		// applied so an interleaved publish cannot be overwritten backwards.
		var subMu sync.Mutex
		subMu.Lock()
		phase, last, unsub := run.Subscribe(func(u installer.Update) {
			subMu.Lock()
			defer subMu.Unlock()
			a.tasks.mgr.update(taskID, u)
		})
		a.tasks.mgr.setInstaller(taskID, kind, version, phase)
		if last != nil {
			a.tasks.mgr.update(taskID, *last)
		}
		subMu.Unlock()
		a.emitLog(logSource, fmt.Sprintf("Waiting for in-progress %s installer download (%s)...", kind, version))

		select {
		case <-ctx.Done():
			unsub()
			return nil, context.Canceled
		case <-run.Done():
			unsub()
			if run.Err() == nil {
				a.tasks.mgr.clearInstallerPhase(taskID)
				return run.Result(), nil
			}
			if errors.Is(run.Err(), context.Canceled) {
				// Pausing a standalone download stops any VM creation waiting on it
				// cleanly; if another VM creation owned the download and was canceled,
				// take over the download while this task is still active.
				if run.OwnerKind() == "installer-download" || ctx.Err() != nil {
					return nil, context.Canceled
				}
				continue
			}
			return nil, run.Err()
		}
	}
}

func hasCompleteCachedInstaller(items []installer.Cached, kind, version string) bool {
	mapped := make([]imagesvc.CachedItem, len(items))
	for i, c := range items {
		mapped[i] = imagesvc.CachedItem{
			Kind:    c.Kind,
			Version: c.Version,
			Title:   c.Title,
			Partial: c.Partial,
		}
	}
	return imagesvc.HasCompleteCached(mapped, kind, version)
}
