package app

// Online runtime install from GitHub Releases (internal/runtime/remote.go).
// Downloads run as "runtime-install" tasks, so progress shows in the status bar.

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	runtimesvc "github.com/Nwflower/reims-go/internal/service/runtime"
	"github.com/Nwflower/reims-go/internal/version"
)

func (a *App) baseCtx() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.baseCtxLocked()
}

func (a *App) baseCtxLocked() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) includeAlpha() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return rt.NormalizeChannel(a.cfg.RuntimeChannel) == rt.ChannelAlpha
}

const updateCacheTTL = 5 * time.Minute

func (a *App) runtimeSource() *runtimesvc.Service {
	if !fyRunMacOSHost() {
		return &a.updates.remote
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.updates.fyRun == nil {
		source := rt.DefaultSource()
		source.Kind = rt.FyRunKind
		a.updates.fyRun = runtimesvc.New(&source)
	}
	return a.updates.fyRun
}

// ListRemoteRuntimes lists published runtimes for the configured channel.
func (a *App) ListRemoteRuntimes() ([]rt.Remote, error) {
	return a.runtimeSource().ListRemote(a.baseCtx(), a.includeAlpha(), true)
}

// SetRuntimeChannel picks "stable" or "alpha" for online installs
// ("candidate", the old name for alpha, is still accepted).
func (a *App) SetRuntimeChannel(channel string) error {
	normalized, err := runtimesvc.NormalizeChannel(channel)
	if err != nil {
		return err
	}
	return runtimeChanged(a, a.setPreference(func(cfg *config.Config) { cfg.RuntimeChannel = normalized }))
}

// InstallRuntimeOnline downloads, verifies and installs a published runtime
// ("" or "latest" for the newest on the channel) and makes it active. It runs
// in the background and returns the task ID; CancelTask pauses the download,
// which resumes on the next install.
func (a *App) InstallRuntimeOnline(commit string) (string, error) {
	a.mu.Lock()
	if err := a.requireWritableDataRootLocked(); err != nil {
		a.mu.Unlock()
		return "", err
	}
	cfg := *a.cfg
	a.mu.Unlock()

	subject := strings.TrimSpace(commit)
	if subject == "" {
		subject = "latest"
	}
	for _, t := range a.tasks.mgr.list() {
		if t.Kind == "runtime-install" && t.Status == TaskRunning {
			return t.ID, nil
		}
	}
	a.ensureTaskEmitter()
	ctx, cancel := context.WithCancel(a.baseCtx())
	id := a.tasks.mgr.start("runtime-install", subject, "", cancel)
	go func() {
		defer cancel()
		res, err := a.installRuntime(ctx, &cfg, commit, id)
		switch {
		case err == nil:
			a.tasks.mgr.finish(id, res, nil)
		case ctx.Err() != nil:
			a.emitLog("runtime", "Runtime download paused; installing again continues where it stopped")
			a.tasks.mgr.finish(id, "", context.Canceled)
		default:
			a.emitLog("runtime", "Runtime install error: "+err.Error())
			a.tasks.mgr.finish(id, "", err)
		}
		a.emitStateChangedScope("runtime")
	}()
	return id, nil
}

func (a *App) installRuntime(ctx context.Context, cfg *config.Config, commit, taskID string) (string, error) {
	step := func(msg string) {
		a.emitLog("runtime", msg)
		a.tasks.mgr.update(taskID, host.Update{Kind: host.KindStep, Message: msg, Percent: -1})
	}
	res, err := a.runtimeSource().FetchAndInstall(ctx, cfg, commit, rt.NormalizeChannel(cfg.RuntimeChannel) == rt.ChannelAlpha, runtimesvc.FetchOptions{
		OnLookup: func() {
			step("Looking up runtime releases")
		},
		OnDownloadStart: func(r rt.Remote) {
			step("Downloading runtime " + r.Commit)
		},
		OnProgress: func(r rt.Remote, done, total int64) {
			a.tasks.mgr.update(taskID, host.Update{
				Kind: host.KindProgress, Step: "downloading runtime " + r.Commit,
				Done: done, Total: total, Percent: percent(done, total),
			})
		},
		OnInstallStart: func(r rt.Remote) {
			step("Installing runtime " + r.Commit)
		},
		Activate: func(_ context.Context, cfg *config.Config, commit string) (string, error) {
			if fyRunMacOSHost() {
				commit = rt.FyRunKind + "/" + commit
			}
			return a.activateInstalledRuntime(cfg, commit)
		},
	})
	if err != nil {
		return "", err
	}
	a.emitLog("runtime", fmt.Sprintf("Installed runtime %s (%s), active runtime %s", res.Commit, res.Channel, res.Active))
	return res.Commit, nil
}

func percent(done, total int64) float64 {
	if total <= 0 {
		return -1
	}
	return float64(done) * 100 / float64(total)
}

type appUpdateCacheEntry struct {
	at   time.Time
	info version.UpdateInfo
}

type appUpdateCacheState struct {
	sync.Mutex
	entries map[string]appUpdateCacheEntry
}

// SetAppUpdateChannel picks "stable", "alpha", or "dev" for Reims-Go client
// updates. Selecting "alpha" or "dev" also preserves old executables and
// downloaded installers on startup so users can roll back safely.
func (a *App) SetAppUpdateChannel(channel string) error {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case version.ChannelStable, version.ChannelAlpha, version.ChannelDev:
		channel = version.NormalizeChannel(channel)
	default:
		return fmt.Errorf("unknown app update channel %q", channel)
	}
	if err := a.setPreference(func(cfg *config.Config) { cfg.AppUpdateChannel = channel }); err != nil {
		return err
	}
	a.updates.ready.Lock()
	a.updates.ready.version, a.updates.ready.path, a.updates.ready.sha256 = "", "", ""
	a.updates.ready.Unlock()
	return nil
}

// CheckAppUpdate checks GitHub Releases for a newer Reims-Go version on the
// configured app update channel. Results are cached per channel for 5 minutes
// unless force is true.
func (a *App) CheckAppUpdate(force bool) (version.UpdateInfo, error) {
	a.mu.Lock()
	ch := version.ChannelStable
	if a.cfg != nil {
		ch = version.NormalizeChannel(a.cfg.AppUpdateChannel)
	}
	a.mu.Unlock()

	if !force {
		a.updates.appUpdate.Lock()
		if entry, ok := a.updates.appUpdate.entries[ch]; ok && time.Since(entry.at) < updateCacheTTL {
			info := entry.info
			a.updates.appUpdate.Unlock()
			return info, nil
		}
		a.updates.appUpdate.Unlock()
	}

	info, err := version.DefaultSource().CheckUpdate(a.baseCtx(), version.Version, ch)
	if err != nil {
		return info, err
	}
	a.updates.appUpdate.Lock()
	if a.updates.appUpdate.entries == nil {
		a.updates.appUpdate.entries = make(map[string]appUpdateCacheEntry)
	}
	a.updates.appUpdate.entries[ch] = appUpdateCacheEntry{at: time.Now(), info: info}
	a.updates.appUpdate.Unlock()
	return info, nil
}

func validateExternalHTTPSURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\"'<>\\") {
		return "", fmt.Errorf("refusing to open invalid URL")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("refusing to open invalid URL")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("refusing to open non-HTTPS URL")
	}
	return u.String(), nil
}

// OpenURL opens an HTTPS link in the host's default browser.
func (a *App) OpenURL(raw string) error {
	clean, err := validateExternalHTTPSURL(raw)
	if err != nil {
		return err
	}
	return a.ui.Current().BrowserOpenURL(clean)
}
