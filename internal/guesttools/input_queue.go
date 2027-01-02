package guesttools

import (
	"net/http"
	"strconv"
	"time"
)

// All queue operations run under Server.mu, including registration changes.
type inputQueue[T any] struct {
	pending  []*T
	active   map[string]*T
	notify   chan struct{}
	waiters  int
	lastPoll time.Time
}

func newInputQueue[T any]() inputQueue[T] {
	return inputQueue[T]{active: make(map[string]*T), notify: make(chan struct{})}
}

func (q *inputQueue[T]) ready() bool {
	return q.waiters > 0 || (!q.lastPoll.IsZero() && time.Since(q.lastPoll) <= 35*time.Second)
}

func (q *inputQueue[T]) enqueue(item *T) {
	q.pending = append(q.pending, item)
	close(q.notify)
	q.notify = make(chan struct{})
}

func (q *inputQueue[T]) take(id func(*T) string) (*T, <-chan struct{}) {
	if len(q.pending) == 0 {
		return nil, q.notify
	}
	item := q.pending[0]
	q.pending[0] = nil
	q.pending = q.pending[1:]
	q.active[id(item)] = item
	return item, nil
}

// pollGuestInput owns the waiter for one authenticated session. The callbacks
// run under s.mu. beforeTake may prune expired entries.
func pollGuestInput[T any](s *Server, w http.ResponseWriter, r *http.Request,
	queue func(*registeredVM) *inputQueue[T], id func(*T) string, beforeTake func(*registeredVM),
) *T {
	snap := s.authenticate(r)
	if snap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil
	}
	waitSec := MaxLongPollSec
	if n, err := strconv.Atoi(r.URL.Query().Get("wait")); err == nil && n >= 0 {
		waitSec = min(n, MaxLongPollSec)
	}

	s.mu.Lock()
	vm := s.vms[snap.key]
	if vm == nil || vm.token != snap.token || vm.regGen != snap.regGen {
		s.mu.Unlock()
		http.Error(w, "vm not found", http.StatusNotFound)
		return nil
	}
	q := queue(vm)
	q.waiters++
	q.lastPoll = time.Now()
	s.mu.Unlock()
	valid := func() bool { return s.vms[snap.key] == vm && vm.token == snap.token }
	defer func() {
		s.mu.Lock()
		// A token rotation reuses the object. Always release our waiter,
		// but never refresh timestamps for a different session.
		q.waiters--
		if valid() {
			q.lastPoll = time.Now()
			if r.Context().Err() == nil {
				vm.lastSeenUnixNano.Store(q.lastPoll.UnixNano())
			}
		}
		s.mu.Unlock()
	}()

	timer := time.NewTimer(time.Duration(waitSec) * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if !valid() {
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		if beforeTake != nil {
			beforeTake(vm)
		}
		item, notify := q.take(id)
		s.mu.Unlock()
		if item != nil {
			return item
		}
		select {
		case <-notify:
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
			return nil
		case <-r.Context().Done():
			return nil
		}
	}
}
