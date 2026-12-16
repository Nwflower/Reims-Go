package app

// Online runtime install from GitHub Releases (internal/runtime/remote.go).
// Downloads run as "runtime-install" tasks, so progress shows in the status bar.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/version"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) baseCtx() context.Context {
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

// remoteCache keeps the release list per channel for a while: GitHub allows 60
// unauthenticated API requests an hour, and the host page, first launch and
// the CLI all ask for it.
type remoteCacheEntry struct {
	at   time.Time
	list []rt.Remote
}

var remoteCache struct {
	sync.Mutex
	entries map[bool]remoteCacheEntry
}

const updateCacheTTL = 5 * time.Minute

// ListRemoteRuntimes lists published runtimes for the configured channel.
func (a *App) ListRemoteRuntimes() ([]rt.Remote, error) {
	alpha := a.includeAlpha()
	remoteCache.Lock()
	if entry, ok := remoteCache.entries[alpha]; ok && entry.list != nil && time.Since(entry.at) < updateCacheTTL {
		list := entry.list
		remoteCache.Unlock()
		return list, nil
	}
	remoteCache.Unlock()

	list, err := rt.DefaultSource().ListRemote(a.baseCtx(), alpha)
	if err != nil {
		return nil, err
	}
	remoteCache.Lock()
	if remoteCache.entries == nil {
		remoteCache.entries = make(map[bool]remoteCacheEntry)
	}
	remoteCache.entries[alpha] = remoteCacheEntry{at: time.Now(), list: list}
	remoteCache.Unlock()
	return list, nil
}

// SetRuntimeChannel picks "stable" or "alpha" for online installs
// ("candidate", the old name for alpha, is still accepted).
func (a *App) SetRuntimeChannel(channel string) error {
	switch channel {
	case rt.ChannelStable, rt.ChannelAlpha, "candidate":
		channel = rt.NormalizeChannel(channel)
	default:
		return fmt.Errorf("unknown channel %q", channel)
	}
	return a.setPreference(func(cfg *config.Config) { cfg.RuntimeChannel = channel })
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
	for _, t := range tasks.list() {
		if t.Kind == "runtime-install" && t.Status == TaskRunning {
			return t.ID, nil
		}
	}
	a.ensureTaskEmitter()
	ctx, cancel := context.WithCancel(a.baseCtx())
	id := tasks.start("runtime-install", subject, "", cancel)
	go func() {
		defer cancel()
		res, err := a.installRuntime(ctx, &cfg, commit, id)
		switch {
		case err == nil:
			tasks.finish(id, res, nil)
		case ctx.Err() != nil:
			a.emitLog("runtime", "Runtime download paused; installing again continues where it stopped")
			tasks.finish(id, "", context.Canceled)
		default:
			a.emitLog("runtime", "Runtime install error: "+err.Error())
			tasks.finish(id, "", err)
		}
		a.emitStateChanged()
	}()
	return id, nil
}

func (a *App) installRuntime(ctx context.Context, cfg *config.Config, commit, taskID string) (string, error) {
	src := rt.DefaultSource()
	step := func(msg string) {
		a.emitLog("runtime", msg)
		tasks.update(taskID, host.Update{Kind: host.KindStep, Message: msg, Percent: -1})
	}
	step("Looking up runtime releases")
	// An explicit commit may be an alpha even on the stable channel: the
	// user asked for it by name.
	list, err := src.ListRemote(ctx, rt.NormalizeChannel(cfg.RuntimeChannel) == rt.ChannelAlpha || (commit != "" && commit != "latest"))
	if err != nil {
		return "", err
	}
	r, err := rt.Pick(list, commit)
	if err != nil {
		return "", err
	}

	if !rt.IsInstalled(cfg, r.Commit) {
		step("Downloading runtime " + r.Commit)
		path, err := src.Download(ctx, *r, rt.DownloadsDir(cfg), func(done, total int64) {
			tasks.update(taskID, host.Update{
				Kind: host.KindProgress, Step: "downloading runtime " + r.Commit,
				Done: done, Total: total, Percent: percent(done, total),
			})
		})
		if err != nil {
			return "", err
		}
		step("Installing runtime " + r.Commit)
		inst, err := rt.InstallFromArchive(cfg, path)
		if err != nil {
			return "", err
		}
		_ = os.Remove(path) // the unpacked runtime is what's kept
		r.Commit = inst.Commit
	}

	active, err := a.activateInstalledRuntime(cfg, r.Commit)
	if err != nil {
		return "", err
	}
	a.emitLog("runtime", fmt.Sprintf("Installed runtime %s (%s), active runtime %s", r.Commit, r.Channel, active))
	return r.Commit, nil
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

var appUpdateCache struct {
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
	appUpdateReady.Lock()
	appUpdateReady.version, appUpdateReady.path, appUpdateReady.sha256 = "", "", ""
	appUpdateReady.Unlock()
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

	// On Linux the GUI is installed as a distribution package; the Windows
	// self-updater cannot replace it and must not surface an update banner.
	if goruntime.GOOS != "windows" {
		return version.UpdateInfo{Current: version.Version, Channel: ch}, nil
	}

	if !force {
		appUpdateCache.Lock()
		if entry, ok := appUpdateCache.entries[ch]; ok && time.Since(entry.at) < updateCacheTTL {
			info := entry.info
			appUpdateCache.Unlock()
			return info, nil
		}
		appUpdateCache.Unlock()
	}

	info, err := version.DefaultSource().CheckUpdate(a.baseCtx(), version.Version, ch)
	if err != nil {
		return info, err
	}
	appUpdateCache.Lock()
	if appUpdateCache.entries == nil {
		appUpdateCache.entries = make(map[string]appUpdateCacheEntry)
	}
	appUpdateCache.entries[ch] = appUpdateCacheEntry{at: time.Now(), info: info}
	appUpdateCache.Unlock()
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
	if a.ctx == nil {
		return errors.New("window context not ready")
	}
	wailsRuntime.BrowserOpenURL(a.ctx, clean)
	return nil
}
