package vm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

func TestStaleFyRunRecordsAreReadOnly(t *testing.T) {
	vm := driver.VMListItem{DriverID: driver.BuiltinReimsMacOSDriverID, Dir: t.TempDir(), State: "stopped"}
	pid := os.Getpid()
	created, _ := host.ProcessCreateTime(uint32(pid))
	path := filepath.Join(vm.Dir, "fyrun.state.json")
	for _, data := range []string{
		"{", `{"pid":-1,"created_at":1}`, `{"pid":4294967297,"created_at":1}`,
		fmt.Sprintf(`{"pid":%d,"created_at":%d}`, pid, created), // current process has the wrong image
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, image := resolveProcess(vm); got.State != "stopped" || got.PID != nil || image == FyRunImage {
			t.Fatalf("stale record accepted: %q, %+v", data, got)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != data {
			t.Fatalf("observer changed the state file: %q, %v", raw, err)
		}
	}
}

func TestWatchExitsTracksRunningPIDs(t *testing.T) {
	gone := 999999 // no such process: WaitProcessExit reports it exited at once
	stopped := driver.VMListItem{Name: "m1", State: "stopped"}
	running := driver.VMListItem{Name: "m0", State: "running", PID: &gone}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	exits := make(chan struct{}, 4)
	watched := map[int]bool{}
	WatchExits(ctx, []driver.VMListItem{running, stopped}, watched, func() { exits <- struct{}{} })
	WatchExits(ctx, []driver.VMListItem{running, stopped}, watched, func() { exits <- struct{}{} })
	if len(watched) != 1 || !watched[gone] {
		t.Fatalf("watched = %v, want only %d", watched, gone)
	}
	if runtime.GOOS == "windows" {
		select {
		case <-exits:
		case <-time.After(3 * time.Second):
			t.Fatal("onExit not called for an exited process")
		}
		select {
		case <-exits:
			t.Fatal("a PID already watched must not get a second waiter")
		case <-time.After(300 * time.Millisecond):
		}
	}

	running.State = "stopped"
	WatchExits(ctx, []driver.VMListItem{running, stopped}, watched, func() {})
	if len(watched) != 0 {
		t.Fatalf("watched = %v, want empty once the VM stopped", watched)
	}
}
