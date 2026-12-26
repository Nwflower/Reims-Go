package vm

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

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
