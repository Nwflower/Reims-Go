package vm

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"golang.org/x/sys/windows"
)

const (
	partialCoverage = 1
	fullCoverage    = 2
)

// DirWatcher serializes directory replacement with migration and shutdown.
// Set Wake before first use. It must not call back into the watcher.
type DirWatcher struct {
	Wake func()

	mu       sync.Mutex
	closed   bool
	dirs     []string
	stop     windows.Handle
	done     chan struct{}
	coverage atomic.Uint32
	// Written by the waiter, read by replace only after joining it.
	retryAfter time.Time
}

func (w *DirWatcher) Active() bool       { return w.coverage.Load() != 0 }
func (w *DirWatcher) FullCoverage() bool { return w.coverage.Load() == fullCoverage }

// Refresh checks admission under the same lock as Pause. Once migration
// fences the root and calls Pause, even an in-flight poll can't reopen it.
func (w *DirWatcher) Refresh(usable func() bool, root func() string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.Wake == nil {
		return
	}
	var dirs []string
	if usable() {
		dirs = inventoryDirs(root())
	}
	wanted := len(dirs)
	dirs = slices.DeleteFunc(dirs, func(path string) bool {
		info, err := os.Stat(path)
		return err != nil || !info.IsDir()
	})
	full := len(dirs) == wanted
	if !w.Active() || !slices.Equal(w.dirs, dirs) || full != w.FullCoverage() {
		w.replace(dirs, full)
	}
}

func inventoryDirs(root string) []string {
	if root == "" {
		return nil
	}
	cfg := config.Config{DataRoot: root}
	return []string{
		filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms"),
		filepath.Join(cfg.XDGDataDir(), "stambha", "vms"),
		filepath.Join(root, "vms"),
		filepath.Join(root, "linux"),
		filepath.Join(root, "android"),
	}
}

// SetDirs joins the old waiter and releases its handles before replacing it.
func (w *DirWatcher) SetDirs(dirs []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.replace(dirs, true)
	}
}

func (w *DirWatcher) Pause() { w.SetDirs(nil) }

func (w *DirWatcher) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.replace(nil, false)
}

func (w *DirWatcher) replace(dirs []string, full bool) {
	if w.done != nil {
		windows.SetEvent(w.stop)
		<-w.done
		windows.CloseHandle(w.stop)
		w.done, w.dirs = nil, nil
	}
	if len(dirs) == 0 {
		w.retryAfter = time.Time{}
		return
	}
	// WaitForMultipleObjects accepts 64 handles including the stop event.
	if len(dirs) > 63 || time.Now().Before(w.retryAfter) {
		return
	}
	w.start(dirs, full, w.wait)
}

func (w *DirWatcher) start(dirs []string, full bool, wait func([]windows.Handle) error) {
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return
	}
	handles := []windows.Handle{stop}
	const names = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME
	for _, dir := range dirs {
		// Driver-specific roots such as vms/linux-fyrun are nested under vms.
		h, err := windows.FindFirstChangeNotification(dir, true, names)
		if err == nil {
			handles = append(handles, h)
			w.dirs = append(w.dirs, dir)
		}
	}
	if len(handles) == 1 {
		windows.CloseHandle(stop)
		return
	}
	w.stop, w.done = stop, make(chan struct{})
	if full && len(w.dirs) == len(dirs) {
		w.coverage.Store(fullCoverage)
	} else {
		w.coverage.Store(partialCoverage)
	}
	go func() {
		defer close(w.done)
		err := wait(handles)
		w.coverage.Store(0)
		for _, h := range handles[1:] {
			windows.FindCloseChangeNotification(h)
		}
		if err != nil {
			// Re-evaluate a long idle timer now, but don't let a failing
			// filesystem turn the resulting refresh into a wake/retry loop.
			w.retryAfter = time.Now().Add(PollSteady)
			if w.Wake != nil {
				w.Wake()
			}
		}
	}()
}

func (w *DirWatcher) wait(handles []windows.Handle) error {
	// Slot zero wins even during a burst. A finite wait only runs while
	// debouncing, so cancellation interrupts both the idle and quiet waits.
	timeout := uint32(windows.INFINITE)
	for {
		index, err := windows.WaitForMultipleObjects(handles, false, timeout)
		if err != nil || index == windows.WAIT_OBJECT_0 {
			return err
		}
		if index == uint32(windows.WAIT_TIMEOUT) {
			if w.Wake != nil {
				w.Wake()
			}
			timeout = windows.INFINITE
			continue
		}
		if index >= uint32(len(handles)) {
			return windows.ERROR_INVALID_HANDLE
		}
		if err := windows.FindNextChangeNotification(handles[index]); err != nil {
			return err
		}
		timeout = 200
	}
}
