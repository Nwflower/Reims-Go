// Package runtime provides shared portable-runtime application workflows used
// by both the desktop GUI and the CLI.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const remoteCacheTTL = 5 * time.Minute

type remoteCacheEntry struct {
	at   time.Time
	list []rt.Remote
}

// Service coordinates runtime listing, remote caching, archive installation,
// online fetching, activation, and removal across GUI and CLI callers.
type Service struct {
	source *rt.Source

	mu      sync.Mutex
	entries map[bool]remoteCacheEntry
}

// New returns a runtime Service backed by src (or rt.DefaultSource() when nil).
func New(src *rt.Source) *Service {
	return &Service{source: src}
}

// NewForHost returns the Service for the runtime that runs VMs on this host:
// FyRun on Windows x64, the default runtime elsewhere.
func NewForHost() *Service {
	source := rt.DefaultSource()
	if rt.HostRuntimePlatform() == "windows-x86_64" {
		source.Kind = rt.FyRunKind
	}
	return New(&source)
}

func (s *Service) remoteSource() rt.Source {
	if s != nil && s.source != nil {
		return *s.source
	}
	return rt.DefaultSource()
}

// NormalizeChannel validates and normalizes a runtime update channel name.
func NormalizeChannel(raw string) (string, error) {
	switch raw {
	case rt.ChannelStable, rt.ChannelAlpha, "candidate":
		return rt.NormalizeChannel(raw), nil
	default:
		return "", fmt.Errorf("unknown channel %q", raw)
	}
}

// ListRemote lists published runtimes for the given channel, optionally using
// the in-memory 5-minute TTL cache.
func (s *Service) ListRemote(ctx context.Context, alpha, useCache bool) ([]rt.Remote, error) {
	if useCache && s != nil {
		s.mu.Lock()
		if entry, ok := s.entries[alpha]; ok && entry.list != nil && time.Since(entry.at) < remoteCacheTTL {
			list := entry.list
			s.mu.Unlock()
			return list, nil
		}
		s.mu.Unlock()
	}

	list, err := s.remoteSource().ListRemote(ctx, alpha)
	if err != nil {
		return nil, err
	}
	if s != nil {
		s.mu.Lock()
		if s.entries == nil {
			s.entries = make(map[bool]remoteCacheEntry)
		}
		s.entries[alpha] = remoteCacheEntry{at: time.Now(), list: list}
		s.mu.Unlock()
	}
	return list, nil
}

// ActivateFn activates an installed runtime commit and returns the resulting
// active commit ID.
type ActivateFn func(ctx context.Context, cfg *config.Config, commit string) (string, error)

// InstallArchive unpacks a local runtime archive, translates in-use errors, and
// activates non-Stambha runtimes through activate.
func (s *Service) InstallArchive(ctx context.Context, cfg *config.Config, loc i18n.Locale, archivePath string, activate ActivateFn) (*rt.Installed, string, error) {
	inst, err := rt.InstallFromArchive(cfg, archivePath)
	if err != nil {
		if errors.Is(err, rt.ErrRuntimeInUse) {
			return nil, "", i18n.NewCodedError(loc, "E_RUNTIME_IN_USE", "runtime.install_in_use", nil, err)
		}
		return nil, "", err
	}
	if inst.Kind == rt.StambhaKind {
		return inst, "", nil
	}
	if inst.Kind != "" && inst.Kind != rt.DefaultKind {
		if err := rt.ActivateForKind(ctx, cfg, inst.Kind, inst.Commit, nil); err != nil {
			inst.Active = false
			return inst, "", err
		}
		inst.Active = true
		return inst, inst.Kind + "/" + inst.Commit, nil
	}
	active, err := runActivate(ctx, cfg, inst.Commit, activate)
	if err != nil {
		inst.Active = false
		return inst, "", err
	}
	inst.Active = active == inst.Commit
	return inst, active, nil
}

// FetchOptions customizes progress, logging, and activation hooks for FetchAndInstall.
type FetchOptions struct {
	OnLookup        func()
	OnDownloadStart func(r rt.Remote)
	OnProgress      func(r rt.Remote, done, total int64)
	OnDownloadDone  func()
	OnInstallStart  func(r rt.Remote)
	Activate        ActivateFn
}

// FetchResult summarizes the runtime resolved and activated by FetchAndInstall.
type FetchResult struct {
	Commit     string
	Channel    string
	Active     string
	Downloaded bool
}

// FetchAndInstall resolves commit (or "latest") on the remote source, downloads
// and installs it when missing, removes the temporary archive, and activates it.
func (s *Service) FetchAndInstall(ctx context.Context, cfg *config.Config, commit string, includeAlpha bool, opts FetchOptions) (FetchResult, error) {
	src := s.remoteSource()
	if opts.OnLookup != nil {
		opts.OnLookup()
	}
	want := strings.TrimSpace(commit)
	explicit := want != "" && want != "latest"
	list, err := src.ListRemote(ctx, includeAlpha || explicit)
	if err != nil {
		return FetchResult{}, err
	}
	picked, err := rt.Pick(list, want)
	if err != nil {
		return FetchResult{}, err
	}
	res := FetchResult{Commit: picked.Commit, Channel: picked.Channel}
	if !rt.IsInstalled(cfg, picked.Commit) {
		if opts.OnDownloadStart != nil {
			opts.OnDownloadStart(*picked)
		}
		path, dlErr := src.Download(ctx, *picked, rt.DownloadsDir(cfg), func(done, total int64) {
			if opts.OnProgress != nil {
				opts.OnProgress(*picked, done, total)
			}
		})
		if opts.OnDownloadDone != nil {
			opts.OnDownloadDone()
		}
		if dlErr != nil {
			return FetchResult{}, dlErr
		}
		if opts.OnInstallStart != nil {
			opts.OnInstallStart(*picked)
		}
		inst, err := rt.InstallFromArchive(cfg, path)
		if err != nil {
			return FetchResult{}, err
		}
		_ = os.Remove(path)
		res.Commit = inst.Commit
		res.Downloaded = true
	}
	target := res.Commit
	if picked.Kind == rt.FyRunKind {
		target = rt.FyRunKind + "/" + target
	}
	active, err := runActivate(ctx, cfg, target, opts.Activate)
	if err != nil {
		return FetchResult{}, err
	}
	res.Active = active
	return res, nil
}

func runActivate(ctx context.Context, cfg *config.Config, commit string, activate ActivateFn) (string, error) {
	if activate != nil {
		return activate(ctx, cfg, commit)
	}
	if err := rt.Activate(ctx, cfg, commit, nil); err != nil {
		return "", err
	}
	return cfg.ActiveRuntime, nil
}

// TranslateActivateError localizes known runtime activation errors.
func TranslateActivateError(loc i18n.Locale, commit string, err error) error {
	if errors.Is(err, rt.ErrNotFound) {
		return errors.New(i18n.T(loc, "runtime.not_found", commit))
	}
	return err
}

// Remove deletes an installed runtime and maps domain errors to localized text.
func Remove(cfg *config.Config, loc i18n.Locale, commit string) (*rt.Installed, error) {
	inst, err := rt.Remove(cfg, commit)
	if err != nil {
		switch {
		case errors.Is(err, rt.ErrNotFound):
			return nil, errors.New(i18n.T(loc, "runtime.not_found", commit))
		case errors.Is(err, rt.ErrRemoveActive):
			return nil, errors.New(i18n.T(loc, "runtime.remove_active", commit))
		case errors.Is(err, rt.ErrBundledRuntime):
			return nil, errors.New(i18n.T(loc, "runtime.remove_bundled"))
		case errors.Is(err, rt.ErrRuntimeInUse):
			return nil, errors.New(i18n.T(loc, "runtime.remove_in_use", commit))
		default:
			return nil, err
		}
	}
	return inst, nil
}
