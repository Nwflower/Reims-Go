package vm

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestInventoryInterval(t *testing.T) {
	for _, tc := range []struct {
		state                   string
		err                     error
		transitioning, watching bool
		want                    time.Duration
	}{
		{"stopped", nil, false, false, 10 * time.Second},
		{"stopped", nil, false, true, 30 * time.Second},
		{"running", nil, false, true, 10 * time.Second},
		{"starting", nil, false, true, 10 * time.Second},
		{"stopped", nil, true, true, 2 * time.Second},
		{"stopped", errors.New("partial inventory"), false, true, 10 * time.Second},
	} {
		rows := []driver.VMListItem{{State: tc.state}}
		if got := InventoryInterval(rows, tc.err, tc.transitioning, tc.watching); got != tc.want {
			t.Errorf("%+v: got %s", tc, got)
		}
	}
}

func TestDirWatcherNames(t *testing.T) {
	root := t.TempDir()
	candidate := filepath.Join(root, "vms", "linux-fyrun")
	wakes := make(chan time.Time, 8)
	w := &DirWatcher{Wake: func() { wakes <- time.Now() }}
	defer w.Close()
	refresh := func() { w.Refresh(func() bool { return true }, func() string { return root }) }
	refresh()
	if w.Active() {
		t.Fatal("watched an empty data root")
	}
	if err := os.MkdirAll(candidate, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(candidate, "existing")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	refresh()
	if w.Active() != (runtime.GOOS == "windows") {
		t.Fatalf("active=%v", w.Active())
	}
	if w.FullCoverage() || InventoryInterval(nil, nil, false, w.FullCoverage()) != PollSteady {
		t.Fatal("partial directory coverage must retain the normal poll interval")
	}
	if !w.Active() {
		return
	}
	quiet := func() {
		t.Helper()
		select {
		case <-wakes:
			t.Fatal("unexpected poll wake")
		case <-time.After(350 * time.Millisecond):
		}
	}
	if err := os.WriteFile(file, []byte("metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "unrelated"), 0700); err != nil {
		t.Fatal(err)
	}
	quiet()
	check := func(name string, change func(string) error) {
		t.Helper()
		start := time.Now()
		for _, vm := range []string{"one", "two", "three"} {
			if err := change(filepath.Join(candidate, vm)); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case at := <-wakes:
			delay := at.Sub(start)
			t.Logf("%s to wake: %.2f ms", name, float64(delay)/float64(time.Millisecond))
			if delay < 150*time.Millisecond {
				t.Fatal("wake not debounced")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing wake for " + name)
		}
		quiet()
	}
	check("create", func(dir string) error { return os.Mkdir(dir, 0700) })
	check("delete", os.Remove)
	for _, dir := range []string{"data/reims-ctl/vms", "linux", "android"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	if w.FullCoverage() {
		t.Fatal("missing Stambha directory counted as covered")
	}
	candidate = filepath.Join(root, "data", "stambha", "vms")
	if err := os.MkdirAll(candidate, 0700); err != nil {
		t.Fatal(err)
	}
	refresh()
	if !w.FullCoverage() || InventoryInterval(nil, nil, false, w.FullCoverage()) != 30*time.Second {
		t.Fatal("all five inventory roots should permit idle backoff")
	}
	check("Stambha create", func(dir string) error { return os.Mkdir(dir, 0700) })
}

func TestDirWatcherRelease(t *testing.T) {
	for _, op := range []string{"replace", "pause", "close"} {
		t.Run(op, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "old")
			dir := filepath.Join(root, "vms")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			w := &DirWatcher{}
			defer w.Close()
			w.SetDirs([]string{dir})
			if w.Active() != (runtime.GOOS == "windows") {
				t.Fatalf("active=%v", w.Active())
			}
			if err := os.Mkdir(filepath.Join(dir, "pending"), 0700); err != nil {
				t.Fatal(err)
			}
			switch op {
			case "replace":
				w.SetDirs([]string{t.TempDir()})
			case "pause":
				w.Pause()
			case "close":
				w.Close()
			}
			moved := filepath.Join(base, "new")
			if err := os.Rename(root, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(moved); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDirWatcherConcurrentClose(t *testing.T) {
	dirs := []string{t.TempDir(), t.TempDir()}
	w := &DirWatcher{}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for range 20 {
				w.SetDirs(dirs)
				w.Active()
				w.Pause()
			}
			if i%2 == 0 {
				w.Close()
			}
		})
	}
	wg.Wait()
	w.SetDirs(dirs)
	if w.Active() {
		t.Fatal("closed watcher restarted")
	}
	for _, dir := range dirs {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
}
