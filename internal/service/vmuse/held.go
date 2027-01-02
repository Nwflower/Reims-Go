package vmuse

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync/atomic"
	"time"
)

// HeldMap is owned by one host and serialized by its existing held-input
// mutex. ReleaseOnly captures the original console and identity at press.
type HeldMap map[string]map[string]*Held
type ReleaseOnly func(context.Context, []string, []string) error

var heldSequence atomic.Uint64

type Held struct {
	instance      Binding
	keys, buttons map[string]bool
	Generation    uint64
	timer         *time.Timer
	Release       ReleaseOnly
}

func (r *Held) Matches(b Binding) bool {
	if r == nil {
		return false
	}
	v := r.instance
	if v.Token == "" || b.Token == "" {
		return v.Token == b.Token
	}
	return v.sameConsole(b)
}

// A detached release has its own immutable snapshot. Its completion can
// never touch a later generation, even after removal and recreation.
func (h HeldMap) Note(id, key, name string, button, down bool, release ReleaseOnly, b Binding) (retire func(context.Context) error) {
	if !down && !h[id][key].Matches(b) {
		return nil
	}
	if old := h[id][key]; old != nil && !old.Matches(b) {
		keys, buttons, _ := h.Snapshot(id, key)
		h.Forget(id, key)
		if old.Release != nil {
			retire = func(ctx context.Context) error { return old.retire(ctx, keys, buttons) }
		}
	}
	if h[id] == nil {
		h[id] = make(map[string]*Held)
	}
	r := h[id][key]
	if r == nil {
		r = &Held{keys: map[string]bool{}, buttons: map[string]bool{}, Release: release, instance: b}
		h[id][key] = r
	}
	if down && release != nil {
		r.Release, r.instance = release, b
	}
	set := r.keys
	if button {
		set = r.buttons
	}
	if down {
		set[name] = true
	} else {
		delete(set, name)
	}
	r.Generation = heldSequence.Add(1)
	return retire
}

func (h HeldMap) Drop(id, key string, keys, buttons []string, gen uint64) bool {
	r := h[id][key]
	if r == nil || gen != 0 && gen != r.Generation {
		return false
	}
	for _, k := range keys {
		delete(r.keys, k)
	}
	for _, b := range buttons {
		delete(r.buttons, b)
	}
	r.Generation = heldSequence.Add(1)
	return true
}

func (h HeldMap) Arm(id, key string, d time.Duration, release func(string, string, uint64)) {
	r := h[id][key]
	if r == nil {
		return
	}
	if len(r.keys)+len(r.buttons) == 0 {
		h.Forget(id, key)
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	gen := r.Generation
	r.timer = time.AfterFunc(d, func() { release(id, key, gen) })
}

func (h HeldMap) Forget(id, key string) {
	if r := h[id][key]; r != nil && r.timer != nil {
		r.timer.Stop()
	}
	delete(h[id], key)
	if len(h[id]) == 0 {
		delete(h, id)
	}
}
func (h HeldMap) Snapshot(id, key string) ([]string, []string, uint64) {
	r := h[id][key]
	if r == nil {
		return nil, nil, 0
	}
	return slices.Sorted(maps.Keys(r.keys)), slices.Sorted(maps.Keys(r.buttons)), r.Generation
}

// An old ledger may no longer occupy the current slot. Keep its snapshot
// through two independent, identity-checked attempts and fence that process
// if neither attempt confirms release. Never retry against the new route.
func (r *Held) retire(ctx context.Context, keys, buttons []string) error {
	var err error
	for range 2 {
		attempt, cancel := context.WithTimeout(ctx, 175*time.Millisecond)
		err = r.Release(attempt, keys, buttons)
		cancel()
		if err == nil || errors.Is(err, ErrEnded) {
			return err
		}
	}
	r.instance.Process.Block()
	return err
}
