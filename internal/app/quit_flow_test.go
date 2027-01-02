package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func TestStopListedVMs(t *testing.T) {
	for _, tc := range []struct {
		name, wantErr string
	}{
		{name: "all stopped"},
		{name: "failure", wantErr: "无法关闭虚拟机「two」，已取消退出。"},
		{name: "still running", wantErr: "无法关闭虚拟机「two」，已取消退出。"},
		{name: "timeout", wantErr: "虚拟机「two」关机超时，已取消退出。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				vms := []driver.VMListItem{
					{Name: "one", State: "running"}, {Name: "off", State: "stopped"},
					{Name: "two", State: "running"}, {Name: "saved", State: "suspended"}, {Name: "three", State: "running"},
				}
				var calls []string
				lists := 0
				err := vmsvc.StopListedVMs(t.Context(), i18n.ZhCN, func(context.Context) ([]driver.VMListItem, error) {
					lists++
					return vms, nil
				}, func(ctx context.Context, vm driver.VMListItem) error {
					name := vm.Name
					calls = append(calls, name)
					if name == "two" {
						switch tc.name {
						case "failure":
							return errors.New("stop failed")
						case "still running":
							return nil
						case "timeout":
							started := time.Now()
							<-ctx.Done()
							if elapsed := time.Since(started); elapsed != 10*time.Second {
								t.Errorf("shutdown timed out after %v, want 10s", elapsed)
							}
							return errors.New("exit status 1")
						}
					}
					for i := range vms {
						if vms[i].Name == name {
							vms[i].State = "stopped"
						}
					}
					return nil
				})
				want := []string{"one", "two", "three"}
				if tc.wantErr != "" {
					if tc.name != "still running" {
						want = want[:2]
					}
					if err == nil || err.Error() != tc.wantErr {
						t.Fatalf("error = %v, want %q", err, tc.wantErr)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if (tc.name == "all stopped" || tc.name == "still running") && lists != 2 {
					t.Fatalf("got %d enumerations, want 2", lists)
				}
				if !slices.Equal(calls, want) {
					t.Fatalf("stop calls = %v, want %v", calls, want)
				}
			})
		})
	}
}

func TestQuitAppLeavesVMsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &App{cfg: config.Default(), vm: vmInventoryController{lastVMs: []driver.VMListItem{{Name: "one", State: "running"}}}}
		release, err := a.beginVMStart()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		done := make(chan struct{})
		go func() {
			a.QuitApp()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			if !a.shell.allowQuit || a.shell.quitMode != "" {
				t.Fatalf("tray exit: allowQuit=%v mode=%q", a.shell.allowQuit, a.shell.quitMode)
			}
		default:
			t.Fatal("tray exit waited for VM operations")
		}
	})
}

type pendingCreateDriver struct {
	*appSecondDriver
	started  chan struct{}
	canceled chan struct{}
	finish   chan struct{}
}

func (d *pendingCreateDriver) Create(ctx context.Context, _ driver.CreateRequest, _, _ io.Writer) error {
	close(d.started)
	<-ctx.Done()
	close(d.canceled)
	<-d.finish
	return ctx.Err()
}

func TestForceQuitCancelsDriverCreateBeforeWaiting(t *testing.T) {
	for _, id := range []string{"test-driver", guest.AppleDriverID(), driver.BuiltinFyRunArm64DriverID} {
		t.Run(id, func(t *testing.T) {
			t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
			synctest.Test(t, func(t *testing.T) {
				drv := &pendingCreateDriver{
					appSecondDriver: &appSecondDriver{id: id},
					started:         make(chan struct{}), canceled: make(chan struct{}), finish: make(chan struct{}),
				}
				a := newDisplayTestApp(t, drv)
				create := make(chan error, 1)
				go func() { create <- a.CreateVMWithDriver(driver.CreateRequest{DriverID: id, Name: "guest"}) }()
				<-drv.started
				quit := make(chan error, 1)
				go func() { quit <- a.ForceQuitApp() }()
				<-drv.canceled
				if release, err := config.LockForMigration(i18n.EnUS); err == nil {
					release()
					t.Error("migration overlapped driver cleanup")
				}
				synctest.Wait()
				if a.shell.allowQuit {
					t.Error("force quit completed before driver cleanup")
				}
				close(drv.finish)
				if err := <-create; !errors.Is(err, context.Canceled) {
					t.Fatalf("driver create after quit: %v", err)
				}
				if err := <-quit; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestForceQuitCancelsCreateWaitingForInstaller(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	a, _ := newDisplayCtlApp(t, displayCtlFixture{}, true)
	const version = "26.7.3"
	run, _ := a.tasks.installers.acquireOrJoin("offline", version, "existing-download", "installer-download")
	defer a.tasks.installers.complete(run, nil, context.Canceled)
	waiting := make(chan struct{})
	notify := sync.OnceFunc(func() { close(waiting) })
	a.tasks.mgr.emit = func(task Task) {
		if task.Kind == "vm-create" && task.Status == TaskRunning && task.InstallerVersion == version {
			notify()
		}
	}
	create := make(chan error, 1)
	go func() {
		create <- a.CreateVM(reims.CreateOpts{Name: "guest", CPUs: 1, SourceMode: "offline", MacOS: version})
	}()
	select {
	case <-waiting:
	case err := <-create:
		t.Fatalf("create returned before joining download: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("create did not join installer download")
	}
	quit := make(chan error, 1)
	go func() { quit <- a.ForceQuitApp() }()
	select {
	case err := <-create:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("create after quit: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("force quit did not cancel installer wait")
	}
	if err := <-quit; err != nil {
		t.Fatal(err)
	}
}

func TestForceQuitAppWaitsForStartsAndCanRetry(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}}
	release, err := a.beginVMStart()
	if err != nil {
		t.Fatal(err)
	}
	quit := make(chan error, 1)
	go func() { quit <- a.ForceQuitApp() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a.mu.Lock()
		quitting := a.shell.quitMode != ""
		a.mu.Unlock()
		if quitting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("quit did not start")
		}
		time.Sleep(time.Millisecond)
	}
	for _, launch := range []func(driverID, name string) error{a.StartVM, a.ResumeVM} {
		if err := launch("", "new"); err == nil || err.Error() != i18n.T(i18n.EnUS, "quitInProgress") {
			t.Fatalf("launch during shutdown: %v", err)
		}
	}
	a.QuitApp()
	if !a.beforeClose(context.Background()) {
		t.Fatal("another close bypassed the pending shutdown")
	}
	if err := a.ForceQuitApp(); err != nil {
		t.Fatal(err)
	}
	if a.shell.quitMode != "force" || a.shell.allowQuit {
		t.Fatalf("duplicate quit: mode=%q allowQuit=%v", a.shell.quitMode, a.shell.allowQuit)
	}

	// The in-flight start creates a VM entry after the quit request. Without
	// a runtime, shutdown must now fail instead of assuming an empty library.
	dir := filepath.Join(a.cfg.XDGDataDir(), "reims-ctl", "vms", "starting")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-quit; err == nil || a.shell.allowQuit || a.shell.quitMode != "" {
		t.Fatalf("failed shutdown: err=%v allowQuit=%v mode=%q", err, a.shell.allowQuit, a.shell.quitMode)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := a.ForceQuitApp(); err != nil || !a.shell.allowQuit || a.beforeClose(context.Background()) {
		t.Fatalf("retry with empty library: err=%v allowQuit=%v", err, a.shell.allowQuit)
	}
}

func TestForceQuitStopsRunningVMDuringReloadOrReadOnly(t *testing.T) {
	for _, mode := range []string{"reloading", "read_only"} {
		t.Run(mode, func(t *testing.T) {
			var drv *appSecondDriver
			drv = &appSecondDriver{
				id: "test-driver",
				vms: []driver.VMInfo{
					{DriverID: "test-driver", Name: "guest", State: "running"},
				},
				onStop: func() error {
					drv.vms[0].State = "stopped"
					return nil
				},
			}
			a := newDisplayTestApp(t, drv)
			a.mu.Lock()
			if mode == "reloading" {
				a.beginPluginReloadLocked()
			} else {
				a.root.ReadOnly = true
			}
			a.mu.Unlock()

			if err := a.ForceQuitApp(); err != nil {
				t.Fatalf("ForceQuitApp during %s failed: %v", mode, err)
			}
			if !a.shell.allowQuit {
				t.Fatalf("allowQuit = false after ForceQuitApp during %s", mode)
			}
			if drv.stops != 1 || drv.vms[0].State != "stopped" {
				t.Fatalf("stops=%d state=%q, want stops=1 state=stopped", drv.stops, drv.vms[0].State)
			}
		})
	}
}

func TestLifecycleServiceForForceQuitRespectsContextDuringStalledReload(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}}
	a.shell.pluginLifecycleMu.Lock()
	defer a.shell.pluginLifecycleMu.Unlock()
	a.mu.Lock()
	a.beginPluginReloadLocked()
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	svc, err := a.lifecycleServiceForForceQuit(ctx)
	if svc != nil || !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("lifecycleServiceForForceQuit during stalled reload = (%v, %v), want nil and ErrServiceUnavailable", svc, err)
	}
}

func TestForceQuitWaitsForReloadPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &App{}
		a.beginPluginReloadLocked()
		result := make(chan error, 1)
		go func() {
			_, err := a.lifecycleServiceForForceQuit(t.Context())
			result <- err
		}()
		synctest.Wait()
		select {
		case err := <-result:
			t.Fatalf("returned before reload ended: %v", err)
		default:
		}
		a.mu.Lock()
		a.lifecycleSvc = &vmlifecycle.Service{}
		a.shell.finishReloadLocked()
		a.mu.Unlock()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	})
}
