package corehost

import (
	"context"
	"fmt"
	"testing"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/corehost/protocol"
)

// A marker on the same ordered RPC stream proves that the preceding events
// have been acknowledged. Snapshot notifications travel independently.
func (f *fixture) delivered(t *testing.T) []protocol.Event {
	t.Helper()
	const marker = "reims:application-menu-command"
	f.EventsEmit(t.Context(), marker, 123)
	var result []protocol.Event
	for {
		e := take(t, f.native.events)
		switch e.Name {
		case marker:
			return result
		case protocol.StateChanged:
			continue
		default:
			result = append(result, e)
		}
	}
}

func TestPromptReplayUntilResolved(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	confirm := app.ConfirmPrompt{ID: "confirm-1", Title: "Review"}
	elevation := app.ElevationPrompt{ID: "elevate-2", Action: "install"}
	request := func() {
		f.EventsEmit(ctx, confirmRequest, confirm)
		f.EventsEmit(ctx, elevateRequest, elevation)
	}
	check := func(names ...string) {
		t.Helper()
		events := f.delivered(t)
		if len(events) != len(names) {
			t.Fatalf("want %v, got %v", names, events)
		}
		for i, name := range names {
			e := events[i]
			if e.Name != name {
				t.Fatalf("event %d: %v", i, e)
			}
			switch name {
			case confirmRequest:
				obj := e.Args[0].(map[string]any)
				if obj["id"] != confirm.ID || obj["title"] != confirm.Title {
					t.Fatal(e)
				}
			case elevateRequest:
				obj := e.Args[0].(map[string]any)
				if obj["id"] != elevation.ID || obj["action"] != elevation.Action {
					t.Fatal(e)
				}
			}
		}
	}
	reload := func() { f.WindowReloadApp(ctx); f.ready(t) }
	request()
	check(confirmRequest, elevateRequest)
	reload()
	check(confirmRequest, elevateRequest)
	// A matching ID on the wrong event kind cannot dismiss the other prompt.
	f.EventsEmit(ctx, elevateResolved, confirm.ID)
	f.EventsEmit(ctx, confirmResolved, app.ConfirmResolvedEvent{ID: confirm.ID, Reason: "approved"})
	check(elevateResolved, confirmResolved)
	reload()
	check(elevateRequest)
	f.EventsEmit(ctx, elevateResolved, elevation.ID)
	check(elevateResolved)
	reload()
	check()

	// An already displayed but unresolved pair must not reach the next view.
	request()
	check(confirmRequest, elevateRequest)
	f.DetachUI()
	take(t, f.revoked)
	f.ui, f.native = shell()
	f.revoked = make(chan struct{})
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	check()
}

func TestResolvedWhileLoading(t *testing.T) {
	f := setup(t)
	f.connect(t, &f.testApp, nil, nil)
	f.EventsEmit(t.Context(), confirmRequest, app.ConfirmPrompt{ID: "expired"})
	f.EventsEmit(t.Context(), confirmResolved, app.ConfirmResolvedEvent{ID: "expired", Reason: "timeout"})
	f.ready(t)
	got := f.delivered(t)
	if len(got) != 1 || got[0].Name != confirmResolved {
		t.Fatalf("replayed expired prompt: %v", got)
	}
}

func TestTaskDeliveryAcrossPages(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	send := func(id, status string, done int64) {
		f.EventsEmit(ctx, taskEvent, app.Task{ID: id, Status: status, Done: done, Result: id + "-result"})
	}
	check := func(want string) {
		t.Helper()
		var got []string
		for _, e := range f.delivered(t) {
			if e.Name != taskEvent {
				t.Fatal(e)
			}
			task := e.Args[0].(map[string]any)
			if task["result"] != task["id"].(string)+"-result" {
				t.Fatal(task)
			}
			got = append(got, fmt.Sprintf("%s/%s/%v", task["id"], task["status"], task["done"]))
		}
		if fmt.Sprint(got) != want {
			t.Fatalf("got %v, want %s", got, want)
		}
	}
	send("early", app.TaskDone, 100)
	f.connect(t, &f.testApp, nil, nil)
	send("cold", app.TaskRunning, 1)
	send("other", app.TaskRunning, 2)
	send("cold", app.TaskDone, 100)
	send("other", app.TaskRunning, 3)
	f.ready(t)
	check("[early/done/100 cold/done/100 other/running/3]")
	send("A", app.TaskDone, 100)
	send("B", app.TaskFailed, 45)
	check("[A/done/100 B/failed/45]")
	send("reload", app.TaskRunning, 2)
	check("[reload/running/2]")
	f.WindowReloadApp(ctx)
	send("reload", app.TaskRunning, 3)
	send("reload", app.TaskCanceled, 4)
	send("parallel", app.TaskDone, 99)
	f.ready(t)
	check("[reload/canceled/4 parallel/done/99]")
	if n := f.DroppedEvents(); n != 0 {
		t.Fatal("dropped", n)
	}
}

func TestTaskUpdateDuringAcknowledgement(t *testing.T) {
	f := setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	emit := f.ui.Emit
	f.ui.Emit = func(ctx context.Context, name string, args ...any) {
		if name == taskEvent && args[0].(map[string]any)["status"] == app.TaskRunning {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		emit(ctx, name, args...)
	}
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	f.EventsEmit(t.Context(), taskEvent, app.Task{ID: "a", Status: app.TaskRunning})
	take(t, entered)
	f.EventsEmit(t.Context(), taskEvent, app.Task{ID: "a", Status: app.TaskDone})
	release <- struct{}{}
	events := f.delivered(t)
	if len(events) != 2 || events[1].Args[0].(map[string]any)["status"] != app.TaskDone {
		t.Fatal(events)
	}
}

func TestTaskOverflowKeepsTerminalStates(t *testing.T) {
	f := setup(t)
	f.connect(t, &f.testApp, nil, nil)
	send := func(i int, status string) {
		f.EventsEmit(t.Context(), taskEvent, app.Task{ID: fmt.Sprint(i), Status: status})
	}
	for i := range maxPendingTasks {
		send(i, app.TaskRunning)
	}
	send(0, app.TaskFailed)
	send(0, app.TaskRunning)
	send(maxPendingTasks, app.TaskDone)
	send(maxPendingTasks+1, app.TaskRunning)
	if n := f.DroppedEvents(); n != 2 {
		t.Fatalf("loss count %d", n)
	}
	f.ready(t)
	events := f.delivered(t)
	if len(events) != maxPendingTasks {
		t.Fatal(len(events))
	}
	for i, e := range events {
		task := e.Args[0].(map[string]any)
		expected := i + 1
		if i == 0 {
			expected = 0
		}
		if task["id"] != fmt.Sprint(expected) || i == 0 && task["status"] != app.TaskFailed || i == maxPendingTasks-1 && task["status"] != app.TaskDone {
			t.Fatalf("event %d: %v", i, e)
		}
	}
}

type snapshotApp struct {
	*testApp
	snapshot func() []app.Task
}

func (a *snapshotApp) GetTasks() []app.Task { return a.snapshot() }

func TestTerminalOverflowRecoversFromTaskSnapshot(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	send := func(id, status string) {
		f.EventsEmit(ctx, taskEvent, app.Task{ID: id, Status: status, UpdatedAt: 2})
	}
	api := &snapshotApp{&f.testApp, func() []app.Task {
		// Re-enter the queue while reading the snapshot. The newer terminal
		// update must survive even if the snapshot still says running.
		send("1", app.TaskFailed)
		return []app.Task{
			{ID: "A", Status: app.TaskDone},
			{ID: "1", Status: app.TaskRunning},
			{ID: "2", Status: app.TaskCanceled, UpdatedAt: 3},
			{ID: "active", Status: app.TaskRunning},
		}
	}}
	f.connect(t, api, nil, nil)
	f.ready(t)
	send("A", app.TaskRunning)
	events := f.delivered(t)
	if len(events) != 1 {
		t.Fatal(events)
	}
	if id, status := eventIdentity(events[0]); id != "A" || status != app.TaskRunning {
		t.Fatal(events)
	}

	f.WindowReloadApp(ctx)
	if err := f.pageChanged(f.active.Load(), 2, false); err != nil {
		t.Fatal(err)
	}
	queuedTasks := func() ([]string, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var ids []string
		for _, p := range f.pending {
			if p.Name == taskEvent {
				ids = append(ids, p.taskID)
			}
		}
		return ids, f.taskResync
	}
	send("A", app.TaskDone)
	for i := 1; i <= maxPendingTasks; i++ {
		send(fmt.Sprint(i), app.TaskDone)
		if ids, _ := queuedTasks(); len(ids) != min(i+1, maxPendingTasks) {
			t.Fatalf("queued %d tasks after %d updates", len(ids), i+1)
		}
	}
	ids, resync := queuedTasks()
	if ids[0] != "1" || ids[maxPendingTasks-1] != fmt.Sprint(maxPendingTasks) || !resync || f.DroppedEvents() != 1 {
		t.Fatalf("pending=%v resync=%t lost=%d", ids, resync, f.DroppedEvents())
	}
	f.ready(t)
	got := make(map[string]string)
	for _, e := range f.delivered(t) {
		id, status := eventIdentity(e)
		if e.Name != taskEvent || got[id] != "" {
			t.Fatalf("unexpected or duplicate event %v", e)
		}
		got[id] = status
	}
	if len(got) != maxPendingTasks+2 || got["A"] != app.TaskDone || got["active"] != app.TaskRunning ||
		got["1"] != app.TaskFailed || got["2"] != app.TaskCanceled || got[fmt.Sprint(maxPendingTasks)] != app.TaskDone {
		t.Fatalf("incomplete recovery: %v", got)
	}
}
