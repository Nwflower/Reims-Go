package host

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/host/window"
)

func TestAspectLockHookLifecycle(t *testing.T) {
	var service AspectLockService
	t.Cleanup(service.Close)
	targets := []AspectLockTarget{{PID: uint32(os.Getpid()), RatioW: 16, RatioH: 9}}
	service.Sync(targets)
	hook := service.hook
	if hook == nil || !hook.active() {
		t.Fatal("hook did not start with a target")
	}
	first := service.target(targets[0].PID)
	service.Sync(targets)
	if service.hook != hook || service.target(targets[0].PID) != first {
		t.Fatal("unchanged targets replaced the hook or interrupted a drag")
	}
	service.Sync(nil)
	if service.hook != nil || hook.active() {
		t.Fatal("hook stayed active with no targets")
	}
	service.Sync(targets)
	hook = service.hook
	if hook == nil || !hook.active() {
		t.Fatal("hook did not restart with a target")
	}
	service.Close()
	service.Sync(targets)
	if service.hook != nil || hook.active() {
		t.Fatal("closed service accepted a new target")
	}
}

func TestAspectLockHandlesTrackedWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)),
		0, wsCaption|wsThickFrame|wsSysMenu|wsVisible, 20, 20, 620, 420, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer vcDestroyWindow.Call(hwnd)
	var service AspectLockService
	t.Cleanup(service.Close)
	pid := uint32(os.Getpid())
	hook := aspectLockHook{service: &service, drags: make(map[uintptr]aspectDrag), resize: setWindowRect}
	hook.handle(aspectMoveSizeStart, hwnd)
	if len(hook.drags) != 0 {
		t.Fatal("recorded a drag for an untracked PID")
	}
	service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})
	hook.handle(aspectMoveSizeStart, hwnd)
	before, ok := hook.drags[hwnd]
	if !ok {
		t.Fatal("tracked display window did not start a drag")
	}
	wider := before.window
	wider.Right += 80
	if err := setWindowRect(hwnd, wider, swpNoZOrder|swpNoActivate); err != nil {
		t.Fatal(err)
	}
	hook.handle(aspectMoveSizeEnd, hwnd)
	client, snapped, _, ok := aspectWindowRects(hwnd, pid)
	w, h := client.Right-client.Left, client.Bottom-client.Top
	if !ok || snapped == wider || w*9-h*16 < -8 || w*9-h*16 > 8 || len(hook.drags) != 0 {
		t.Fatalf("resize ended at %+v, client %+v, snapshot count %d", snapped, client, len(hook.drags))
	}
	hook.handle(aspectMoveSizeStart, hwnd)
	service.Sync(nil)
	service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})
	if err := setWindowRect(hwnd, wider, swpNoZOrder|swpNoActivate); err != nil {
		t.Fatal(err)
	}
	hook.handle(aspectMoveSizeEnd, hwnd)
	_, unchanged, _, ok := aspectWindowRects(hwnd, pid)
	if !ok || unchanged != wider {
		t.Fatalf("an earlier drag changed the window after target removal: %+v, want %+v", unchanged, wider)
	}
}

func TestAspectLockRemovingOneOfTwoTargetsWaitsForResize(t *testing.T) {
	var service AspectLockService
	a := AspectLockTarget{PID: 101, RatioW: 16, RatioH: 9}
	b := AspectLockTarget{PID: 102, RatioW: 16, RatioH: 9}
	enteredResize := make(chan bool)
	releaseResize := make(chan struct{})
	resized := make(chan struct{})
	hook := &aspectLockHook{
		service: &service,
		done:    make(chan struct{}),
		resize: func(uintptr, WindowRect, uintptr) error {
			locked := !service.applyMu.TryLock()
			if !locked {
				service.applyMu.Unlock()
			}
			enteredResize <- locked
			<-releaseResize
			close(resized)
			return nil
		},
	}
	service.hook = hook
	service.Sync([]AspectLockTarget{a, b})
	removedTarget := service.target(a.PID)
	applied := make(chan error, 1)
	go func() { applied <- hook.apply(1, removedTarget, WindowRect{}) }()
	locked := <-enteredResize
	removing := make(chan struct{})
	removed := make(chan bool, 1)
	go func() {
		close(removing)
		service.Sync([]AspectLockTarget{b})
		select {
		case <-resized:
			removed <- true
		default:
			removed <- false
		}
	}()
	<-removing
	close(releaseResize)
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if finished := <-removed; !locked || !finished || service.target(a.PID) != nil || service.target(b.PID) == nil {
		t.Fatalf("resize held apply lock = %t, finished before Sync returned = %t, current A = %v, B = %v",
			locked, finished, service.target(a.PID), service.target(b.PID))
	}
	hook.resize = func(uintptr, WindowRect, uintptr) error {
		t.Fatal("stale callback resized the removed target")
		return nil
	}
	if err := hook.apply(1, removedTarget, WindowRect{}); err != nil {
		t.Fatal(err)
	}
	close(hook.done)
	service.Close()
}

func TestAspectLockShutdownLetsCallbackRecheckClearedTarget(t *testing.T) {
	for _, stop := range []struct {
		name string
		run  func(*AspectLockService)
	}{
		{"no targets", func(s *AspectLockService) { s.Sync(nil) }},
		{"close", (*AspectLockService).Close},
	} {
		t.Run(stop.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var service AspectLockService
				hook := &aspectLockHook{
					service: &service,
					done:    make(chan struct{}),
					resize: func(uintptr, WindowRect, uintptr) error {
						t.Error("callback resized after shutdown cleared the target")
						return nil
					},
				}
				service.hook = hook
				const pid = 101
				service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})
				target := service.target(pid)
				closed := make(chan struct{})
				go func() {
					stop.run(&service)
					close(closed)
				}()
				synctest.Wait()
				if service.target(pid) != nil {
					t.Error("shutdown waited for the hook before clearing its target")
				}
				// Model the hook thread delivering its last callback before it exits.
				if service.applyMu.TryRLock() {
					service.applyMu.RUnlock()
					if err := hook.apply(1, target, WindowRect{}); err != nil {
						t.Error(err)
					}
				} else {
					t.Error("shutdown held the apply lock while waiting for the callback")
				}
				close(hook.done)
				<-closed
				if service.hook != nil {
					t.Error("shutdown left the hook attached")
				}
			})
		})
	}
}

func TestAspectLockApplyDoesNotBlockOnHungWindowThread(t *testing.T) {
	created := make(chan uintptr, 1)
	release := make(chan struct{})
	destroyed := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(destroyed)
		class, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)),
			0, wsCaption|wsThickFrame|wsSysMenu, 20, 20, 620, 420, 0, 0, 0, 0)
		created <- hwnd
		if hwnd == 0 {
			return
		}
		// Keep this window thread blocked without pumping messages until the test ends.
		<-release
		vcDestroyWindow.Call(hwnd)
	}()
	hwnd := <-created
	if hwnd == 0 {
		t.Fatal("CreateWindowExW returned 0")
	}
	defer func() {
		close(release)
		<-destroyed
	}()

	var service AspectLockService
	t.Cleanup(service.Close)
	pid := uint32(os.Getpid())
	service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})
	target := service.target(pid)

	var seenFlags uintptr
	hook := aspectLockHook{
		service: &service,
		drags:   make(map[uintptr]aspectDrag),
		resize: func(h uintptr, r WindowRect, flags uintptr) error {
			seenFlags = flags
			return setWindowRect(h, r, flags)
		},
	}

	done := make(chan error, 1)
	go func() {
		done <- hook.apply(hwnd, target, WindowRect{Left: 20, Top: 20, Right: 720, Bottom: 440})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("apply on hung window thread failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("apply blocked on an unresponsive window thread")
	}
	if seenFlags&swpAsyncWindowPos == 0 {
		t.Fatalf("apply flags = %#x, want SWP_ASYNCWINDOWPOS (%#x) set", seenFlags, swpAsyncWindowPos)
	}

	syncDone := make(chan struct{})
	go func() {
		service.Sync(nil)
		service.Close()
		close(syncDone)
	}()
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Sync/Close blocked while target window thread remained unresponsive")
	}
}

func TestAspectLockHandleSkipsWindowLockedByFullscreenToggle(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)),
		0, wsCaption|wsThickFrame|wsSysMenu|wsVisible, 20, 20, 620, 420, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer vcDestroyWindow.Call(hwnd)

	var service AspectLockService
	t.Cleanup(service.Close)
	pid := uint32(os.Getpid())
	service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})

	resized := false
	hook := aspectLockHook{
		service: &service,
		drags:   make(map[uintptr]aspectDrag),
		resize: func(uintptr, WindowRect, uintptr) error {
			resized = true
			return nil
		},
	}
	hook.handle(aspectMoveSizeStart, hwnd)
	if _, ok := hook.drags[hwnd]; !ok {
		t.Fatal("expected initial drag snapshot before fullscreen lock")
	}

	releaseFullscreen, locked := window.TryLock(hwnd)
	if !locked {
		t.Fatal("could not lock test window")
	}
	defer releaseFullscreen()

	done := make(chan struct{})
	go func() {
		hook.handle(aspectMoveSizeEnd, hwnd)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handle blocked on fullscreen window lock")
	}
	if resized {
		t.Fatal("handle resized window while fullscreen toggle held the lock")
	}

	syncDone := make(chan struct{})
	go func() {
		service.Sync(nil)
		service.Close()
		close(syncDone)
	}()
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Sync/Close blocked while fullscreen toggle held the window lock")
	}
}

func TestAspectLockReceivesRealWinEventCallback(t *testing.T) {
	notifyWinEvent := user32.NewProc("NotifyWinEvent")
	var service AspectLockService
	t.Cleanup(service.Close)
	pid := uint32(os.Getpid())
	service.Sync([]AspectLockTarget{{PID: pid, RatioW: 16, RatioH: 9}})

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		class, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)),
			0, wsCaption|wsThickFrame|wsSysMenu|wsVisible, 20, 20, 620, 420, 0, 0, 0, 0)
		if hwnd == 0 {
			done <- err
			return
		}
		defer vcDestroyWindow.Call(hwnd)
		_, before, _, ok := aspectWindowRects(hwnd, pid)
		if !ok {
			done <- os.ErrInvalid
			return
		}
		notifyWinEvent.Call(aspectMoveSizeStart, hwnd, 0, 0)
		time.Sleep(50 * time.Millisecond)
		wider := before
		wider.Right += 120
		if err := setWindowRect(hwnd, wider, swpNoZOrder|swpNoActivate); err != nil {
			done <- err
			return
		}
		notifyWinEvent.Call(aspectMoveSizeEnd, hwnd, 0, 0)

		deadline := time.Now().Add(2 * time.Second)
		var msg winMsg
		for time.Now().Before(deadline) {
			for {
				has, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1)
				if has == 0 {
					break
				}
				vcDispatchMsg.Call(uintptr(unsafe.Pointer(&msg)))
			}
			client, cur, _, ok := aspectWindowRects(hwnd, pid)
			if ok && cur != wider {
				w, h := client.Right-client.Left, client.Bottom-client.Top
				if w*9-h*16 >= -18 && w*9-h*16 <= 18 {
					done <- nil
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		done <- os.ErrDeadlineExceeded
	}()
	if err := <-done; err != nil {
		t.Fatalf("real WinEvent callback did not snap window: %v", err)
	}
}

const (
	wsCaption    = 0x00C00000
	wsThickFrame = 0x00040000
	wsSysMenu    = 0x00080000
	wsVisible    = 0x10000000
)
