package corehost

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
)

type subscription struct {
	name string
	fn   func(...any)
}

func (h *RemoteUIHost) EventsOn(ctx context.Context, name string, fn func(...any)) func() {
	s := &subscription{name, fn}
	h.mu.Lock()
	if h.subscribers == nil {
		h.subscribers = make(map[*subscription]struct{})
	}
	h.subscribers[s] = struct{}{}
	h.mu.Unlock()
	return func() { h.mu.Lock(); delete(h.subscribers, s); h.mu.Unlock() }
}

func (h *RemoteUIHost) notify(e protocol.Event) {
	h.mu.Lock()
	var callbacks []func(...any)
	for s := range h.subscribers {
		if s.name == e.Name {
			callbacks = append(callbacks, s.fn)
		}
	}
	h.mu.Unlock()
	for _, fn := range callbacks {
		fn(e.Args...)
	}
}

func durable(name string) bool {
	switch name {
	case "reims:tray-new-vm", "reims:tray-select-vm", "reims:tray-discard-suspend", "reims:runtime-warning":
		return true
	}
	return false
}

func reliable(name string) bool {
	switch name {
	case taskEvent, confirmRequest, confirmResolved, "reims:confirm-close-downloads", elevateRequest, elevateResolved,
		"reims:host-drop", "reims:host-drop-ack", "reims:application-menu-command":
		return true
	}
	return durable(name)
}

const (
	maxPendingEvents = 64
	maxPendingTasks  = 64
	taskEvent        = "reims:task"
	confirmRequest   = "reims:confirm-request"
	confirmResolved  = "reims:confirm-resolved"
	elevateRequest   = "reims:elevate-request"
	elevateResolved  = "reims:elevate-resolved"
)

type promptKey struct{ kind, id string }

// The ordered queue also holds acknowledged prompts. Their page marker
// suppresses duplicates on this page without losing the original order.
type queuedEvent struct {
	protocol.Event
	shownOn  uint64
	taskID   string
	terminal bool
}

func eventIdentity(e protocol.Event) (id, status string) {
	if len(e.Args) == 0 {
		return "", ""
	}
	switch value := e.Args[0].(type) {
	case app.ConfirmPrompt:
		return value.ID, ""
	case app.ElevationPrompt:
		return value.ID, ""
	case app.ConfirmResolvedEvent:
		return value.ID, ""
	case app.Task:
		return value.ID, value.Status
	case string:
		return value, ""
	case map[string]any:
		id, _ = value["id"].(string)
		status, _ = value["status"].(string)
	case map[string]string:
		return value["id"], value["status"]
	}
	return id, status
}

func (h *RemoteUIHost) publish(v *view) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.active.CompareAndSwap(nil, v)
}

func (h *RemoteUIHost) retire(v *view) {
	v.authority.Lock()
	v.attached.Store(false)
	v.authority.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	// Only unacknowledged tray actions and warnings may cross UI generations.
	kept := h.pending[:0]
	for _, e := range h.pending {
		if durable(e.Name) {
			kept = append(kept, e)
		}
	}
	clear(h.pending[len(kept):])
	h.pending = kept
	v.unresolved = nil
	h.active.CompareAndSwap(v, nil)
}

func (v *view) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (h *RemoteUIHost) DroppedEvents() uint64 { return h.dropped.Load() }

func (h *RemoteUIHost) EventsEmit(ctx context.Context, name string, data ...any) {
	if ctx.Err() != nil {
		return
	}
	if reliable(name) {
		h.queue(ctx, protocol.Event{Name: name, Args: data})
		return
	}
	v := h.active.Load()
	if v == nil || !v.ready.Load() {
		return
	}
	if err := v.conn.Emit(name, data); errors.Is(err, coreipc.ErrBusy) || errors.Is(err, coreipc.ErrTooLarge) {
		h.dropped.Add(1)
		_ = v.conn.Emit(protocol.StateChanged, []bool{true})
	}
}

func (h *RemoteUIHost) queue(ctx context.Context, e protocol.Event) {
	h.mu.Lock()
	v := h.active.Load()
	if ctx.Err() != nil || v == nil && !durable(e.Name) && e.Name != taskEvent {
		h.mu.Unlock()
		return
	}
	overflow := h.enqueueLocked(v, e)
	h.mu.Unlock()
	if overflow {
		h.dropped.Add(1)
		if v != nil && e.Name != taskEvent && !durable(e.Name) {
			// Losing a prompt or dismissal could leave a stale approval active.
			_ = v.conn.Close()
			return
		}
		if v != nil && v.ready.Load() {
			_ = v.conn.Emit(protocol.StateChanged, []bool{true})
		}
	}
	if v != nil {
		v.signal()
	}
}

func (h *RemoteUIHost) enqueueLocked(v *view, e protocol.Event) (overflow bool) {
	id, status := eventIdentity(e)
	item := &queuedEvent{Event: e}
	switch e.Name {
	case taskEvent:
		item.taskID = id
		item.terminal = terminalStatus(status)
		return h.queueTask(item)
	case confirmRequest, elevateRequest:
		if id == "" {
			return true
		}
		if v.unresolved[promptKey{e.Name, id}] != nil {
			return false
		}
	case confirmResolved, elevateResolved:
		kind := confirmRequest
		if e.Name == elevateResolved {
			kind = elevateRequest
		}
		key := promptKey{kind, id}
		if old := v.unresolved[key]; old != nil {
			h.remove(old)
			delete(v.unresolved, key)
		}
	}
	ordinary := 0
	for _, p := range h.pending {
		if p.Name != taskEvent {
			ordinary++
		}
	}
	if ordinary >= maxPendingEvents {
		return true
	}
	if e.Name == confirmRequest || e.Name == elevateRequest {
		if v.unresolved == nil {
			v.unresolved = make(map[promptKey]*queuedEvent)
		}
		v.unresolved[promptKey{e.Name, id}] = item
	}
	h.pending = append(h.pending, item)
	return false
}

func terminalStatus(status string) bool {
	return status == app.TaskDone || status == app.TaskFailed || status == app.TaskCanceled
}

// One slot per task, independent of the prompt/tray budget. Replace the
// pointer so a delayed acknowledgment cannot remove a newer task update.
// A terminal update may displace the oldest running task on overflow.
func (h *RemoteUIHost) queueTask(item *queuedEvent) (overflow bool) {
	if item.taskID == "" {
		return true
	}
	count, oldest, oldestRunning := 0, -1, -1
	for i, p := range h.pending {
		if p.Name != taskEvent {
			continue
		}
		if p.taskID == item.taskID {
			if !p.terminal || item.terminal {
				h.pending[i] = item
			}
			return false
		}
		if oldest < 0 {
			oldest = i
		}
		if oldestRunning < 0 && !p.terminal {
			oldestRunning = i
		}
		count++
	}
	if count >= maxPendingTasks {
		if !item.terminal {
			return true
		}
		if oldestRunning >= 0 {
			oldest = oldestRunning
		} else {
			h.taskResync = true
		}
		h.pending = slices.Delete(h.pending, oldest, oldest+1)
		overflow = true
	}
	h.pending = append(h.pending, item)
	return overflow
}

func (h *RemoteUIHost) remove(item *queuedEvent) {
	if i := slices.Index(h.pending, item); i >= 0 {
		h.pending = slices.Delete(h.pending, i, i+1)
	}
}

func (h *RemoteUIHost) pageChanged(v *view, page uint64, ready bool) error {
	h.mu.Lock()
	if page < v.page || page == v.page && (!ready || v.ready.Load()) {
		h.mu.Unlock()
		return nil
	}
	v.page = page
	v.ready.Store(ready)
	h.mu.Unlock()
	if !ready {
		return nil
	}
	// Always resync, including after pre-ready queue overflow or renderer reload.
	err := v.conn.Emit(protocol.StateChanged, []bool{true})
	v.signal()
	return err
}

// GetTasks has one entry per ID. Merge each entry just before delivery so
// updates queued during the snapshot win ties and terminal states never regress.
// A matching queue slot is consumed by the normal pointer-checked ACK.
func (h *RemoteUIHost) replayTaskLocked(task app.Task) *queuedEvent {
	terminal := terminalStatus(task.Status)
	for _, p := range h.pending {
		if p.Name != taskEvent || p.taskID != task.ID {
			continue
		}
		current, ok := p.Args[0].(app.Task)
		if p.terminal && !terminal || p.terminal == terminal && (!ok || current.UpdatedAt >= task.UpdatedAt) {
			return p
		}
		p.Args = []any{task}
		p.terminal = terminal
		return p
	}
	return &queuedEvent{Event: protocol.Event{Name: taskEvent, Args: []any{task}}, taskID: task.ID, terminal: terminal}
}

// A page transition may race an acknowledgement. Only mark the page that
// accepted the request and never discard a replacement queued mid-call.
func (h *RemoteUIHost) deliver(v *view) {
	var snapshot []app.Task
	var replayPage uint64
	for {
		h.mu.Lock()
		if replayPage != 0 {
			if v.page != replayPage || !v.ready.Load() {
				h.taskResync = true
				snapshot = nil
			}
			if len(snapshot) == 0 {
				replayPage = 0
				snapshot = nil
			}
		}
		var item *queuedEvent
		if v.ready.Load() {
			switch {
			case len(snapshot) > 0:
				item = h.replayTaskLocked(snapshot[0])
				snapshot = snapshot[1:]
			case h.taskResync:
				// Claim this overflow before dropping the lock. A concurrent
				// eviction schedules another pass without growing pending.
				h.taskResync = false
				replayPage = v.page
				h.mu.Unlock()
				snapshot = v.getTasks()
				continue
			default:
				for _, p := range h.pending {
					if p.shownOn != v.page {
						item = p
						break
					}
				}
			}
		}
		if item == nil {
			h.mu.Unlock()
			select {
			case <-v.conn.Closed():
				return
			case <-v.wake:
				continue
			}
		}
		e := item.Event
		e.Page = v.page
		h.mu.Unlock()
		ctx, cancel := context.WithTimeout(v.callbacks, 5*time.Second)
		var accepted bool
		err := v.conn.Call(ctx, protocol.DeliverEvent, e, &accepted)
		cancel()
		if err != nil {
			_ = v.conn.Close()
			return
		}
		h.mu.Lock()
		if accepted {
			switch e.Name {
			case confirmRequest, elevateRequest:
				item.shownOn = e.Page
			case taskEvent:
				if e.Page == v.page {
					h.remove(item)
				}
			default:
				h.remove(item)
			}
		} else if e.Page == v.page {
			v.ready.Store(false)
		}
		h.mu.Unlock()
	}
}
