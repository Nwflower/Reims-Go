package vm

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestDirWatcherFailureWakesOnceAndBacksOff(t *testing.T) {
	root := t.TempDir()
	dirs := inventoryDirs(root)
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	wakes := make(chan bool, 4)
	w := &DirWatcher{}
	w.Wake = func() { wakes <- w.Active() }
	defer w.Close()
	// Use real handles and inject a terminal error at the wait boundary.
	w.start(dirs, true, func([]windows.Handle) error { return windows.ERROR_INVALID_HANDLE })
	select {
	case active := <-wakes:
		if active || w.FullCoverage() {
			t.Fatal("failed watcher still active at wake")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failure left the poller asleep")
	}
	refresh := func() { w.Refresh(func() bool { return true }, func() string { return root }) }
	for range 10 {
		refresh()
		if w.Active() {
			t.Fatal("restarted immediately after a wait failure")
		}
	}
	if time.Until(w.retryAfter) <= 0 {
		t.Fatal("no cooldown")
	}
	w.retryAfter = time.Now().Add(-time.Second)
	refresh()
	if !w.FullCoverage() {
		t.Fatal("watcher did not recover after cooldown")
	}
	w.Pause()
	w.SetDirs([]string{dirs[0], filepath.Join(root, "missing")})
	if !w.Active() || w.FullCoverage() {
		t.Fatal("failed subscription must leave partial coverage")
	}
	w.Close()
	if len(wakes) != 0 {
		t.Fatal("pause or close caused a spurious wake")
	}
}
