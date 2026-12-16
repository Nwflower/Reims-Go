// Package image provides macOS-agnostic image download coordination, cache
// matching, and direct ARM restore image download helpers.
package image

import (
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/host"
)

const (
	PhaseQueued      = "queued"
	PhaseDownloading = "downloading"
)

// Run tracks one active in-process image download so standalone downloads, VM
// creations, and recovery fetches share progress and deduplicate the same item.
type Run[T any] struct {
	key       string
	kind      string
	version   string
	ownerID   string
	ownerKind string
	done      chan struct{}
	res       T
	err       error

	mu         sync.Mutex
	phase      string
	lastUpdate *host.Update
	subs       map[int]func(host.Update)
	nextSub    int
}

func (r *Run[T]) Done() <-chan struct{} { return r.done }
func (r *Run[T]) Result() T             { return r.res }
func (r *Run[T]) Err() error            { return r.err }
func (r *Run[T]) OwnerKind() string     { return r.ownerKind }

func (r *Run[T]) CurrentPhase() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase
}

func (r *Run[T]) Publish(u host.Update) {
	r.mu.Lock()
	switch u.Kind {
	case host.KindNote:
		if u.Message == host.WaitingNote {
			r.phase = PhaseQueued
			cp := u
			r.lastUpdate = &cp
		}
	case host.KindStep, host.KindProgress:
		r.phase = PhaseDownloading
		cp := u
		r.lastUpdate = &cp
	}
	subs := make([]func(host.Update), 0, len(r.subs))
	for _, fn := range r.subs {
		subs = append(subs, fn)
	}
	r.mu.Unlock()
	for _, fn := range subs {
		fn(u)
	}
}

func (r *Run[T]) Subscribe(fn func(host.Update)) (phase string, last *host.Update, unsub func()) {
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

// Coordinator deduplicates concurrent image downloads by (kind, version).
type Coordinator[T any] struct {
	mu     sync.Mutex
	active map[string]*Run[T]
}

// DownloadKey normalizes (kind, version) into a coordinator deduplication key.
func DownloadKey(kind, version string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	v := strings.ToLower(strings.TrimSpace(version))
	if k == "online" && v == "" {
		v = "latest"
	}
	return k + ":" + v
}

// ReserveOrFind atomically joins an existing download for (kind, version) or
// registers a new one owned by the task created via startTask.
func (c *Coordinator[T]) ReserveOrFind(kind, version, ownerKind string, startTask func(initialPhase string) string) (run *Run[T], taskID string, owned bool) {
	key := DownloadKey(kind, version)
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.active[key]; ok {
		return existing, existing.ownerID, false
	}
	phase := PhaseDownloading
	if len(c.active) > 0 {
		phase = PhaseQueued
	}
	taskID = startTask(phase)
	run = &Run[T]{
		key:       key,
		kind:      kind,
		version:   version,
		ownerID:   taskID,
		ownerKind: ownerKind,
		done:      make(chan struct{}),
		phase:     phase,
		subs:      map[int]func(host.Update){},
	}
	if c.active == nil {
		c.active = make(map[string]*Run[T])
	}
	c.active[key] = run
	return run, taskID, true
}

// AcquireOrJoin joins an existing active download or registers taskID as owner.
func (c *Coordinator[T]) AcquireOrJoin(kind, version, taskID, ownerKind string) (run *Run[T], owned bool) {
	run, _, owned = c.ReserveOrFind(kind, version, ownerKind, func(string) string {
		return taskID
	})
	return run, owned
}

// Complete stores the terminal result/error, removes run from the active map,
// and closes run.Done() to wake waiters.
func (c *Coordinator[T]) Complete(run *Run[T], res T, err error) {
	run.res = res
	run.err = err
	c.mu.Lock()
	if c.active[run.key] == run {
		delete(c.active, run.key)
	}
	c.mu.Unlock()
	close(run.done)
}

// HasActive reports whether a download for (kind, version) is currently active.
func (c *Coordinator[T]) HasActive(kind, version string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.active[DownloadKey(kind, version)]
	return ok
}
