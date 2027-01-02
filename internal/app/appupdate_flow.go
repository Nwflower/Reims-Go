package app

// In-app update: download the new release's Windows executable as a tracked
// task, check it against GitHub's assets[].digest SHA-256, then swap it in and
// restart (internal/selfupdate). Running VMs are separate processes and keep
// running; Guest Tools reconnects once the new window is up.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/selfupdate"
	"github.com/Nwflower/reims-go/internal/version"
)

// appUpdateTaskKind is the task kind the frontend watches for update host.
const appUpdateTaskKind = "app-update"

// appUpdateReadyState holds the verified download InstallAppUpdate swaps in.
type appUpdateReadyState struct {
	sync.Mutex
	version string
	path    string
	sha256  string
}

func (a *App) locale() i18n.Locale {
	a.mu.Lock()
	raw := a.cfg.Locale
	a.mu.Unlock()
	return i18n.EffectiveLocale(raw)
}

func (a *App) updateErr(key string, args ...any) error {
	return errors.New(i18n.T(a.locale(), key, args...))
}

func (a *App) updateSupported() error {
	if err := selfupdate.Supported(); err != nil {
		if errors.Is(err, selfupdate.ErrDevBuild) {
			return a.updateErr("err.update_dev_build")
		}
		return err
	}
	return nil
}

func appUpdateDir(dataRoot string) string {
	return filepath.Join(dataRoot, "downloads", "app")
}

// DownloadAppUpdate downloads the newest eligible release on the selected
// update channel in the background and returns the task ID ("app-update",
// subject = the release tag). Canceling keeps the partial file so the next
// download resumes from there.
func (a *App) DownloadAppUpdate() (string, error) {
	if err := a.updateSupported(); err != nil {
		return "", err
	}
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	a.mu.Lock()
	dataRoot := a.cfg.DataRoot
	a.mu.Unlock()

	info, err := a.CheckAppUpdate(false)
	if err != nil {
		return "", err
	}
	switch {
	case !info.HasUpdate:
		return "", a.updateErr("err.update_none")
	case info.DownloadURL == "" || info.AssetName == "":
		return "", a.updateErr("err.update_no_asset")
	case info.AssetSHA256 == "":
		return "", a.updateErr("err.update_no_sums")
	}
	for _, t := range a.tasks.mgr.list() {
		if t.Kind == appUpdateTaskKind && t.Status == TaskRunning {
			return t.ID, nil
		}
	}

	a.ensureTaskEmitter()
	ctx, cancel := context.WithCancel(a.baseCtx())
	id := a.tasks.mgr.start(appUpdateTaskKind, info.Latest, "", cancel)
	go func() {
		defer cancel()
		path, sum, err := selfupdate.Download(ctx, info, appUpdateDir(dataRoot), func(done, total int64) {
			a.tasks.mgr.update(id, host.Update{
				Kind: host.KindProgress, Step: "downloading " + info.AssetName,
				Done: done, Total: total, Percent: percent(done, total),
			})
		})
		switch {
		case err == nil:
			a.updates.ready.Lock()
			a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = info.Latest, path, sum
			a.updates.ready.Unlock()
			a.emitLog("app", fmt.Sprintf("Update %s downloaded and verified (SHA-256 %s)", info.Latest, sum))
			a.tasks.mgr.finish(id, info.Latest, nil)
		case ctx.Err() != nil:
			a.tasks.mgr.finish(id, "", context.Canceled)
		default:
			a.emitLog("app", "Update download error: "+err.Error())
			a.tasks.mgr.finish(id, "", err)
		}
	}()
	return id, nil
}

// InstallAppUpdate swaps the downloaded update in for the running executable,
// starts it, and quits this window. The new window waits for this process to
// exit before it opens. Running VMs are not touched.
func (a *App) InstallAppUpdate() error {
	if err := a.updateSupported(); err != nil {
		return err
	}
	return a.installAppUpdate(selfupdate.Install)
}

func (a *App) drainForUpdate() (<-chan struct{}, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.requireWritableDataRootLocked(); err != nil {
		return nil, err
	}
	if a.shell.allowQuit || a.shell.quitMode != "" || a.shell.shuttingDown {
		return nil, errors.New(i18n.T(a.cfg.Locale, "quitInProgress"))
	}
	a.shell.quitMode = "update"
	return a.vm.drained, nil
}

func (a *App) resumeAfterUpdate() {
	a.mu.Lock()
	if a.shell.quitMode == "update" {
		a.shell.quitMode = ""
	}
	a.mu.Unlock()
}

func (a *App) installAppUpdate(install func(exe, target, newExe string, keepOld bool, args []string) (bool, error)) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	r := &a.updates.ready
	r.Lock()
	ver, path, want := r.version, r.path, r.sha256
	r.Unlock()
	if path == "" {
		return a.updateErr("err.update_not_ready")
	}
	exe, err := selfupdate.Executable()
	if err != nil {
		return err
	}
	if err := selfupdate.Writable(filepath.Dir(exe)); err != nil {
		return a.updateErr("err.update_not_writable", filepath.Dir(exe))
	}
	drained, err := a.drainForUpdate()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			a.resumeAfterUpdate()
		}
	}()
	release, err := corectl.WaitAndHoldUpdate(a.baseCtx(), a.currentDataRoot(), drained)
	if err != nil {
		return err
	}
	defer func() {
		if !committed {
			release()
		}
	}()

	r.Lock()
	defer r.Unlock()
	if r.path != path || r.sha256 != want || r.version != ver {
		return a.updateErr("err.update_changed")
	}
	if got, err := fetch.FileSHA256(path); err != nil || !strings.EqualFold(got, want) {
		r.path = ""
		return a.updateErr("err.update_changed")
	}
	a.mu.Lock()
	channel := version.NormalizeChannel(a.cfg.AppUpdateChannel)
	a.mu.Unlock()
	target := selfupdate.Target(exe, filepath.Base(path))
	hidden := a.shell.uiHealth.hidden()
	args := appwindow.WindowArgs{Background: hidden, WaitPID: uint32(os.Getpid())}.Args()
	started, err := install(exe, target, path, version.KeepsPreviousInstall(channel), args)
	if err != nil {
		a.emitLog("app", "Update: "+err.Error())
	}
	if !started {
		return err
	}
	committed = true
	a.mu.Lock()
	a.shell.releaseUpdate = release
	a.mu.Unlock()
	a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = "", "", ""
	a.emitLog("app", fmt.Sprintf("Started update %s at %s", ver, target))
	// Return to the frontend first, then quit for real (not to the tray).
	go func() {
		time.Sleep(300 * time.Millisecond)
		a.finishUpdateQuit()
	}()
	return nil
}

// finishAppUpdate runs at startup: on the stable channel it removes what an
// earlier swap left next to the executable and, after an update restart, the
// downloaded installer files. On alpha/dev channels those old executables and
// downloaded installers are preserved for safe manual rollback.
func (a *App) finishAppUpdate() {
	if selfupdate.Supported() != nil {
		return
	}
	exe, err := selfupdate.Executable()
	if err != nil {
		return
	}
	a.finishAppUpdateWithExe(exe)
}

func (a *App) finishAppUpdateWithExe(exe string) {
	a.mu.Lock()
	dataRoot := ""
	channel := version.ChannelStable
	if a.cfg != nil {
		dataRoot = a.cfg.DataRoot
		channel = version.NormalizeChannel(a.cfg.AppUpdateChannel)
	}
	a.mu.Unlock()

	keepOld := version.KeepsPreviousInstall(channel)
	if keepOld {
		selfupdate.CleanupStaging(exe)
	} else {
		selfupdate.Cleanup(exe)
	}
	if a.shell.launch.WaitPID == 0 {
		return
	}
	if !keepOld && dataRoot != "" && a.dataRootUsable() {
		_ = os.RemoveAll(appUpdateDir(dataRoot))
	}
	if keepOld {
		a.emitLog("app", fmt.Sprintf("Reims-Go updated to %s (%s channel; previous executable and downloaded installers preserved)", version.Version, channel))
	} else {
		a.emitLog("app", "Reims-Go updated to "+version.Version)
	}
}
