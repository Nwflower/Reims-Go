package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/macos/installer"
)

type installerDownloadFunc func(ctx context.Context, onUpdate func(installer.Update)) (*installer.Result, error)

// installerDownloadRun tracks one active in-process macOS installer download
// so standalone downloads, VM creations and online recovery fetches share
// progress, deduplicate the same release, and surface queueing cleanly.
type installerDownloadRun struct {
	key       string
	kind      string // "offline" | "online" | "ipsw"
	version   string
	ownerID   string
	ownerKind string // "installer-download" | "vm-create" | "recovery-download"
	done      chan struct{}
	res       *installer.Result
	err       error

	mu         sync.Mutex
	phase      string // TaskPhaseQueued | TaskPhaseDownloading
	lastUpdate *installer.Update
	subs       map[int]func(installer.Update)
	nextSub    int
}

func (r *installerDownloadRun) currentPhase() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase
}

func (r *installerDownloadRun) publish(u installer.Update) {
	r.mu.Lock()
	switch u.Kind {
	case installer.KindNote:
		if u.Message == installer.WaitingNote {
			r.phase = TaskPhaseQueued
			cp := u
			r.lastUpdate = &cp
		}
	case installer.KindStep, installer.KindProgress:
		r.phase = TaskPhaseDownloading
		cp := u
		r.lastUpdate = &cp
	}
	subs := make([]func(installer.Update), 0, len(r.subs))
	for _, fn := range r.subs {
		subs = append(subs, fn)
	}
	r.mu.Unlock()
	for _, fn := range subs {
		fn(u)
	}
}

func (r *installerDownloadRun) subscribe(fn func(installer.Update)) (phase string, last *installer.Update, unsub func()) {
	r.mu.Lock()
	id := r.nextSub
	r.nextSub++
	r.subs[id] = fn
	phase = r.phase
	if r.lastUpdate != nil {
		cp := *r.lastUpdate
		last = &cp
	}
	r.mu.Unlock()
	return phase, last, func() {
		r.mu.Lock()
		delete(r.subs, id)
		r.mu.Unlock()
	}
}

type installerCoordinator struct {
	mu     sync.Mutex
	active map[string]*installerDownloadRun
}

func newInstallerCoordinator() *installerCoordinator {
	return &installerCoordinator{active: map[string]*installerDownloadRun{}}
}

var installerDownloads = newInstallerCoordinator()

func installerDownloadKey(kind, version string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	v := strings.ToLower(strings.TrimSpace(version))
	if k == "online" && v == "" {
		v = "latest"
	}
	return k + ":" + v
}

// reserveOrFind atomically joins an existing download for (kind, version) or
// registers a new one owned by the task created via startTask.
func (c *installerCoordinator) reserveOrFind(kind, version, ownerKind string, startTask func(initialPhase string) string) (run *installerDownloadRun, taskID string, owned bool) {
	key := installerDownloadKey(kind, version)
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.active[key]; ok {
		return existing, existing.ownerID, false
	}
	phase := TaskPhaseDownloading
	if len(c.active) > 0 {
		phase = TaskPhaseQueued
	}
	taskID = startTask(phase)
	run = &installerDownloadRun{
		key:       key,
		kind:      kind,
		version:   version,
		ownerID:   taskID,
		ownerKind: ownerKind,
		done:      make(chan struct{}),
		phase:     phase,
		subs:      map[int]func(installer.Update){},
	}
	c.active[key] = run
	return run, taskID, true
}

// acquireOrJoin joins an existing active download for (kind, version) or
// registers taskID as the owner of a new download run.
func (c *installerCoordinator) acquireOrJoin(kind, version, taskID, ownerKind string) (run *installerDownloadRun, owned bool) {
	run, _, owned = c.reserveOrFind(kind, version, ownerKind, func(string) string {
		return taskID
	})
	return run, owned
}

func (c *installerCoordinator) complete(run *installerDownloadRun, res *installer.Result, err error) {
	run.res = res
	run.err = err
	c.mu.Lock()
	if c.active[run.key] == run {
		delete(c.active, run.key)
	}
	c.mu.Unlock()
	close(run.done)
}

func (c *installerCoordinator) completeImage(run *installerDownloadRun, path string, err error) {
	if err != nil {
		c.complete(run, nil, err)
		return
	}
	c.complete(run, &installer.Result{Image: path}, nil)
}

func (c *installerCoordinator) hasActive(kind, version string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.active[installerDownloadKey(kind, version)]
	return ok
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
		run, owned := installerDownloads.acquireOrJoin(kind, version, taskID, ownerKind)
		if owned {
			tasks.setInstaller(taskID, kind, version, run.currentPhase())
			var (
				res *installer.Result
				err error
			)
			completed := false
			defer func() {
				if !completed {
					installerDownloads.complete(run, nil, errors.New("installer download aborted unexpectedly"))
				}
			}()
			res, err = download(ctx, func(u installer.Update) {
				switch u.Kind {
				case installer.KindStep, installer.KindNote:
					a.emitLog(logSource, u.Message)
				}
				tasks.update(taskID, u)
				run.publish(u)
			})
			if ctx.Err() != nil && err != nil {
				err = context.Canceled
			}
			completed = true
			installerDownloads.complete(run, res, err)
			if err == nil {
				tasks.clearInstallerPhase(taskID)
			}
			return res, err
		}

		// Gate live subscriber updates until initial phase & last snapshot are
		// applied so an interleaved publish cannot be overwritten backwards.
		var subMu sync.Mutex
		subMu.Lock()
		phase, last, unsub := run.subscribe(func(u installer.Update) {
			subMu.Lock()
			defer subMu.Unlock()
			tasks.update(taskID, u)
		})
		tasks.setInstaller(taskID, kind, version, phase)
		if last != nil {
			tasks.update(taskID, *last)
		}
		subMu.Unlock()
		a.emitLog(logSource, fmt.Sprintf("Waiting for in-progress %s installer download (%s)...", kind, version))

		select {
		case <-ctx.Done():
			unsub()
			return nil, context.Canceled
		case <-run.done:
			unsub()
			if run.err == nil {
				tasks.clearInstallerPhase(taskID)
				return run.res, nil
			}
			if errors.Is(run.err, context.Canceled) {
				// Pausing a standalone download stops any VM creation waiting on it
				// cleanly; if another VM creation owned the download and was canceled,
				// take over the download while this task is still active.
				if run.ownerKind == "installer-download" || ctx.Err() != nil {
					return nil, context.Canceled
				}
				continue
			}
			return nil, run.err
		}
	}
}

func hasCompleteCachedInstaller(items []installer.Cached, kind, version string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	version = strings.TrimSpace(version)
	if version == "" {
		return false
	}
	for _, c := range items {
		if c.Partial || !strings.EqualFold(c.Kind, kind) {
			continue
		}
		switch kind {
		case "offline":
			if c.Version != "" && strings.EqualFold(c.Version, version) {
				return true
			}
		case "online":
			if !strings.EqualFold(version, "latest") && matchesOnlineInstallerTitle(c.Title, version) {
				return true
			}
		}
	}
	return false
}

func matchesOnlineInstallerTitle(title, target string) bool {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(title))
	name = strings.TrimPrefix(name, "macos ")
	return name == t || strings.ReplaceAll(name, " ", "-") == t
}
