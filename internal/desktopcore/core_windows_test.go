package desktopcore

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/uihost"
	"golang.org/x/sys/windows"
)

const testID = "desktop-core-test"

func serve(t *testing.T, m *manager) *corectl.InstanceLock {
	t.Helper()
	lock, err := acquire(t.Context(), testID, appwindow.WindowArgs{})
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = lock.Start(m.options()); err != nil {
		t.Fatal(err)
	}
	return lock
}

func runChild(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if out, err := executil.RunHidden(ctx, nil, os.Args[0], args...); err != nil {
		t.Fatalf("%v: %v %s", args, err, out)
	}
}

func TestLegacyOwnerPreventsCoreStartup(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	const id = "legacy-arbitration-test"
	mutex, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr("wails-app-"+id+"sim"))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(mutex)
	// Both unsuccessful takeover paths fall through to Run if the window
	// cannot be reached. The mutex must still block app.New and startup.
	for name, w := range map[string]appwindow.WindowArgs{
		"background": {Background: true}, "start": {StartVM: "one"}, "resume": {ResumeVM: "one"},
		"unreachable after takeover": {},
	} {
		t.Run(name, func(t *testing.T) {
			err := Run(id, nil, w, false, func() { t.Fatal("started another desktop") }, func() string {
				t.Fatal("prepared WebView2 while a legacy desktop owns the mutex")
				return ""
			})
			if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
				t.Fatalf("got %v", err)
			}
			lock, err := corectl.AcquireInstanceLock(id)
			if err != nil {
				t.Fatal(err)
			}
			lock.Close()
		})
	}
}

func TestCoreReservesLegacyTarget(t *testing.T) {
	const id = "legacy-target-test"
	focus := make(chan struct{}, 1)
	release, err := reserveLegacy(id, focus)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr("wails-app-"+id+"sim"))
	if h != 0 {
		windows.CloseHandle(h)
	}
	if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		t.Fatal(err)
	}
	user := windows.NewLazySystemDLL("user32.dll")
	hwnd, _, _ := user.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("wails-app-"+id+"-sic"))), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("wails-app-"+id+"-siw"))))
	if hwnd == 0 {
		t.Fatal("old Wails would bypass mutex")
	}
	var data [3]uintptr
	user.NewProc("SendMessageW").Call(hwnd, 0x004a, 0, uintptr(unsafe.Pointer(&data)))
	receive(t, focus)
}

func TestFocusReturnsLaunchError(t *testing.T) {
	m, _ := fixture(t)
	m.hooks.Core.EnsureUI = func() error { return errors.New("cannot spawn UI") }
	serve(t, m)
	c, err := corectl.Discover(t.Context(), testID)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SecondInstance(t.Context(), corectl.SecondInstance{}); err == nil {
		t.Fatal("focus failure acknowledged")
	}
}

func TestServerRejectsLibrarySwitchAfterDiscovery(t *testing.T) {
	m, _ := fixture(t)
	root, other := m.hooks.DataRoot(), t.TempDir()
	var switched, dispatched atomic.Bool
	m.hooks.DataRoot = func() string {
		if switched.Load() {
			return other
		}
		return root
	}
	m.hooks.OnSecondInstanceLaunch = func(uihost.SecondInstanceEvent) error { dispatched.Store(true); return nil }
	serve(t, m)
	c, err := corectl.Discover(t.Context(), testID)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	switched.Store(true)
	if err := c.CloseVM(t.Context(), "same"); err == nil {
		t.Fatal("close crossed library switch")
	}
	for _, w := range []appwindow.WindowArgs{{StartVM: "same", DataRoot: c.Info.DataRoot}, {ResumeVM: "same", DataRoot: c.Info.DataRoot}, {CloseVM: "same", DataRoot: c.Info.DataRoot}, {StartVM: "same"}} {
		if err := c.SecondInstance(t.Context(), corectl.SecondInstance{Args: w.Args()}); err == nil {
			t.Fatalf("accepted %+v", w)
		}
	}
	if dispatched.Load() {
		t.Fatal("dispatched stale request")
	}
}

func TestFocusPropagatesLostView(t *testing.T) {
	for _, mode := range []string{"detached", "during show"} {
		t.Run(mode, func(t *testing.T) {
			m, _ := fixture(t)
			if mode == "detached" {
				m.hooks.Core.EnsureUI = func() error { return nil }
			} else {
				t.Setenv("TEST_EXIT_ON_SHOW", "1")
			}
			serve(t, m)
			c, err := corectl.Discover(t.Context(), testID)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SecondInstance(t.Context(), corectl.SecondInstance{}); err == nil {
				t.Fatal("focus succeeded without a live view")
			}
			if m.ctx.Err() != nil {
				t.Fatal("Core shut down")
			}
		})
	}
}

func TestSecondLaunch(t *testing.T) {
	m, attached := fixture(t)
	requests := make(chan uihost.SecondInstanceEvent, 4)
	original := m.hooks.OnSecondInstanceLaunch
	m.hooks.OnSecondInstanceLaunch = func(req uihost.SecondInstanceEvent) error {
		requests <- req
		if len(req.Args) == 0 {
			return original(req)
		}
		return nil
	}
	serve(t, m)
	for _, w := range []appwindow.WindowArgs{
		{Background: true, StartVM: "one", StartDriver: "linux", Headless: true},
		{Background: true, ResumeVM: "two", StartResult: "result.json"},
		{},
	} {
		runChild(t, append([]string{"test-forward"}, w.Args()...)...)
		if w.StartVM != "" || w.ResumeVM != "" {
			w.DataRoot = m.hooks.DataRoot()
		}
		got := receive(t, requests)
		if !slices.Equal(got.Args, w.Args()) || got.WorkingDirectory == "" {
			t.Fatal(got)
		}
		c, err := corectl.Discover(t.Context(), testID)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if c.Info.DataRoot != m.hooks.DataRoot() || c.Info.UIAttached == w.Background {
			t.Fatal(c.Info)
		}
	}
	if !receive(t, attached).IsAlive() || len(attached) != 0 {
		t.Fatal("focus failed")
	}
}

func TestUpdateAbortAndCommit(t *testing.T) {
	m, _ := fixture(t)
	root := m.hooks.DataRoot()
	resumed := make(chan struct{}, 1)
	resume := m.hooks.ResumeAfterUpdate
	m.hooks.ResumeAfterUpdate = func() { resume(); resumed <- struct{}{} }
	drain := m.hooks.DrainForUpdate
	draining := make(chan struct{})
	wait := make(chan struct{})
	m.hooks.DrainForUpdate = func() (<-chan struct{}, error) {
		ch, err := drain()
		select {
		case <-draining:
			return ch, err
		default:
			close(draining)
			return wait, err
		}
	}
	lock := serve(t, m)
	release, err := config.AcquireVMMutation(root, "in-flight writer")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	c, err := corectl.Discover(t.Context(), testID)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	result := make(chan error, 1)
	go func() { _, err := c.PrepareUpdate(t.Context()); result <- err }()
	receive(t, draining)
	if _, err := drain(); err == nil {
		t.Fatal("second update admitted")
	}
	c.Close()
	receive(t, resumed)
	if receive(t, result) == nil || m.ctx.Err() != nil {
		t.Fatal("disconnect committed update")
	}
	release()
	runChild(t, "test-update")
	receive(t, m.ctx.Done())
	store := journal.NewStore(root)
	if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrRecoveryInProgress) {
		t.Fatal("recovery lock released too soon", err)
	}
	if h, err := store.TryAcquireSessionLock(); !errors.Is(err, journal.ErrSessionActive) {
		if h != nil {
			h.Release()
		}
		t.Fatal("session lock released too soon", err)
	}
	if _, err := drain(); err == nil {
		t.Fatal("unexpected thaw")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckPreflightClean(); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionAndHeadlessQuit(t *testing.T) {
	m, _ := fixture(t)
	thaw, err := config.FreezeVMAdmission(t.Context(), m.hooks.DataRoot(), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer thaw()
	if err := m.app.StartVM("linux", "test"); !errors.Is(err, config.ErrVMAdmissionFrozen) {
		t.Fatal(err)
	}
	for _, err := range []error{m.app.SetGuestPreventSleep("test", true), m.app.SetGuestToolsHostDNS("test", true), m.app.SetDataRoot(t.TempDir())} {
		if !errors.Is(err, config.ErrVMAdmissionFrozen) {
			t.Errorf("frozen mutation: %v", err)
		}
	}
	if err := thaw(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.hooks.DrainForUpdate(); err != nil {
		t.Fatal(err)
	}
	if err := m.app.SetDataRoot(t.TempDir()); !errors.Is(err, config.ErrVMAdmissionFrozen) {
		t.Fatal(err)
	}
	m.hooks.ResumeAfterUpdate()
	m.app.QuitApp()
	receive(t, m.ctx.Done())
}
