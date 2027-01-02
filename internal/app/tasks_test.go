package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func captureTestTasks(a *App) *[]Task {
	sent := &[]Task{}
	a.tasks.mgr.emit = func(x Task) { *sent = append(*sent, x) }
	return sent
}

func TestTaskProgressIsThrottledButStepsAndEndsAlwaysGoOut(t *testing.T) {
	a := &App{}
	sent := captureTestTasks(a)
	id := a.tasks.mgr.start("installer-download", "26.7.1", "", func() {})
	a.tasks.mgr.update(id, installer.Update{Kind: installer.KindStep, Message: "downloading", Percent: -1})
	for i := 1; i <= 50; i++ {
		a.tasks.mgr.update(id, installer.Update{Kind: installer.KindProgress, Done: int64(i), Total: 100, Percent: float64(i)})
	}
	a.tasks.mgr.update(id, installer.Update{Kind: installer.KindProgress, Done: 100, Total: 100, Percent: 100})
	a.tasks.mgr.finish(id, "C:/x.img", nil)

	// start, step, first progress (step unchanged so throttled after), 100%, done.
	if n := len(*sent); n < 4 || n > 6 {
		t.Fatalf("sent %d events: %+v", n, *sent)
	}
	last := (*sent)[len(*sent)-1]
	if last.Status != TaskDone || last.Result != "C:/x.img" || last.Percent != 100 || last.Cancelable {
		t.Fatalf("final = %+v", last)
	}
	if got := a.tasks.mgr.list(); len(got) != 1 || got[0].ID != id {
		t.Fatalf("list = %+v", got)
	}
	a.tasks.mgr.dismiss(id)
	if len(a.tasks.mgr.list()) != 0 {
		t.Fatal("dismissed task still listed")
	}
}

func TestTaskCancelAndFailure(t *testing.T) {
	a := &App{}
	captureTestTasks(a)
	ctx, cancel := context.WithCancel(context.Background())
	id := a.tasks.mgr.start("installer-download", "tahoe", "", cancel)
	if err := a.tasks.mgr.cancel(id); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("cancel did not reach the context")
	}
	a.tasks.mgr.finish(id, "", fmt.Errorf("reims-util: %w", context.Canceled))
	if got := a.tasks.mgr.list()[0]; got.Status != TaskCanceled {
		t.Fatalf("status = %s", got.Status)
	}

	id2 := a.tasks.mgr.start("vm-create", "m1", "m1", nil)
	if err := a.tasks.mgr.cancel(id2); err == nil {
		t.Fatal("a create can't be cancelled")
	}
	a.tasks.mgr.finish(id2, "", errors.New("disk full"))
	for _, x := range a.tasks.mgr.list() {
		if x.ID == id2 && (x.Status != TaskFailed || x.Error != "disk full") {
			t.Fatalf("failed task = %+v", x)
		}
	}
}

func TestCtlTaskWriterRoutesProgressToTheTask(t *testing.T) {
	a := &App{} // no Wails context: emitLog is a no-op
	sent := captureTestTasks(a)
	_, w, finish := a.ctlTaskWriter("vm-create", "macos-tahoe", nil)
	fmt.Fprintln(w, "macos-tahoe: creating the disk")
	for p := 0; p <= 100; p += 5 {
		fmt.Fprintf(w, "macos-tahoe: downloading OpenCore 1.0.8: %d%% of 11 MB\n", p)
	}
	finish(nil)

	var steps []string
	for _, x := range *sent {
		if len(steps) == 0 || steps[len(steps)-1] != x.Step {
			steps = append(steps, x.Step)
		}
	}
	want := []string{"", "creating the disk", "downloading OpenCore 1.0.8"}
	if fmt.Sprint(steps) != fmt.Sprint(want) {
		t.Fatalf("steps = %q, want %q", steps, want)
	}
	final := (*sent)[len(*sent)-1]
	if final.Status != TaskDone || final.Total != 11_000_000 || final.Percent != 100 || final.Subject != "macos-tahoe" {
		t.Fatalf("final = %+v", final)
	}
}

type progressCreateDriver struct{ *appSecondDriver }

func (d *progressCreateDriver) Create(_ context.Context, _ driver.CreateRequest, stdout, _ io.Writer) error {
	fmt.Fprintln(stdout, "Checking the restore image")
	fmt.Fprintln(stdout, "Writing the system image: 40% of 20000.0 MB")
	return nil
}

func TestArm64RestoreReportsProgressToTheCreateDialog(t *testing.T) {
	id := driver.BuiltinFyRunArm64DriverID
	a := newDisplayTestApp(t, &progressCreateDriver{&appSecondDriver{id: id}})
	sent := captureTestTasks(a)
	if err := a.CreateVMWithDriver(driver.CreateRequest{DriverID: id, Name: "macos"}); err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, x := range *sent {
		if x.Kind != "vm-restore" || x.Subject != "macos" || x.VM != vmKeyForDriver(id, "macos") {
			t.Fatalf("task = %+v", x)
		}
		seen = seen || x.Step == "Writing the system image" && x.Percent == 40 && x.Total == 20_000_000_000
	}
	if !seen || (*sent)[len(*sent)-1].Status != TaskDone {
		t.Fatalf("tasks = %+v", *sent)
	}
}

// dismiss drops a finished task, so one test does not see another's.
func (m *taskManager) dismiss(id string) {
	m.mu.Lock()
	if e, ok := m.tasks[id]; ok && e.task.Status != TaskRunning {
		delete(m.tasks, id)
	}
	m.mu.Unlock()
}
