package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/filelock"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func TestPendingRootDropsUIErrorsDuringOpenAndCancels(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	release, err := filelock.Acquire(t.Context(), filepath.Join(root, dataroot.LockFile), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a, h := New(nil, appwindow.WindowArgs{DataRoot: root})
		h.BindContext(ctx)
		defer h.OnShutdown(ctx)
		var report func(...any)
		h.AttachUI(contractUI{
			emit: func(string, ...any) {},
			on: func(name string, f func(...any)) func() {
				if name == "reims:ui-error" {
					report = f
				}
				return func() {}
			},
		})
		done := make(chan struct{})
		go func() { h.OnStartup(ctx); close(done) }()
		synctest.Wait()
		if report == nil || a.dataRootUsable() || a.requireWritableDataRoot() == nil || a.shell.startup.RootReady() {
			t.Fatal("UI not attached or data folder exposed while locked")
		}
		start := time.Now()
		report("early error")
		if _, err := os.Stat(filepath.Join(root, "logs")); !os.IsNotExist(err) {
			t.Fatalf("UI created logs before open: %v", err)
		}
		cancel()
		<-done
		if time.Since(start) != 0 || !a.root.ReadOnly || a.root.Reason != dataroot.ReasonBusy {
			t.Fatalf("event or cancellation blocked on migration: %+v", a.root)
		}
	})
}

func TestStateWaitCanceledBeforeStartup(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	for _, single := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var a *App
			var h Lifecycle
			if single {
				a, h = New(nil, appwindow.WindowArgs{DataRoot: root}, contractUI{})
			} else {
				a, h = New(nil, appwindow.WindowArgs{DataRoot: root})
				h.BindContext(ctx)
			}
			got := make(chan AppState, 1)
			go func() { got <- a.GetStartupState() }()
			synctest.Wait()
			if len(got) != 0 {
				t.Fatal("unopened workspace published before startup")
			}
			cancel()
			h.OnShutdown(ctx)
			if state := <-got; !state.DataRoot.ReadOnly || state.DataRoot.Reason != dataroot.ReasonBusy {
				t.Fatalf("unsafe canceled state: %+v", state.DataRoot)
			}
		})
	}
}

func TestBoundStateWaitsForReadOnlyRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	a, hooks := New(nil, appwindow.WindowArgs{DataRoot: root})
	// An unbound App is also useful without a desktop startup.
	_ = a.GetState()
	synctest.Test(t, func(t *testing.T) {
		hooks.BindContext(t.Context())
		got := make(chan AppState, 2)
		go func() { got <- a.GetState() }()
		go func() { got <- a.GetStartupState() }()
		synctest.Wait()
		if len(got) != 0 {
			t.Fatal("state returned before root was opened")
		}
		a.mu.Lock()
		a.root = dataroot.Status{Dir: root, ReadOnly: true}
		a.mu.Unlock()
		a.shell.startup.RootOpened()
		for range 2 {
			if state := <-got; !state.DataRoot.ReadOnly || state.DataRoot.Dir != root {
				t.Fatalf("workspace exposed before read-only status: %+v", state.DataRoot)
			}
		}
	})
}

func TestStartupStateReportsLoadingInsteadOfMissingDrivers(t *testing.T) {
	root := t.TempDir()
	a := &App{cfg: &config.Config{DataRoot: root}}
	a.shell.startup = hostsvc.NewStartup()

	got := make(chan AppState, 1)
	go func() { got <- a.GetStartupState() }()
	select {
	case <-got:
		t.Fatal("GetStartupState returned before the data folder was opened")
	case <-time.After(50 * time.Millisecond):
	}
	a.mu.Lock()
	a.root = dataroot.Status{Dir: root}
	a.mu.Unlock()
	a.shell.startup.RootOpened()

	var s AppState
	select {
	case s = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("GetStartupState did not return after the data folder was opened")
	}
	if !s.Host.Probing || !s.VMsLoading || s.VMListError != "" || s.DataRoot.Dir != root {
		t.Errorf("startup state: probing = %t, loading = %t, error = %q, root = %q", s.Host.Probing, s.VMsLoading, s.VMListError, s.DataRoot.Dir)
	}
	if s.Host.WSL != nil || len(s.Host.GPUs) != 0 || len(s.Optimizations) != 0 {
		t.Errorf("startup state ran deferred probes: wsl = %v, gpus = %v, optimizations = %v", s.Host.WSL, s.Host.GPUs, s.Optimizations)
	}

	full := a.GetState()
	if full.Host.Probing || !full.VMsLoading || full.VMListError != "" {
		t.Errorf("full state while starting: probing = %t, loading = %t, error = %q", full.Host.Probing, full.VMsLoading, full.VMListError)
	}

	// Drivers that never came up are an error once startup is over.
	a.shell.startup.Finish()
	if s := a.GetState(); s.VMsLoading || s.VMListError == "" {
		t.Errorf("state after startup: loading = %t, error = %q, want the driver error", s.VMsLoading, s.VMListError)
	}
}

func TestDriversStartingOnlyExcusesMissingDrivers(t *testing.T) {
	a := &App{}
	a.shell.startup = hostsvc.NewStartup()
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("list failed"), false},
		{&ServiceUnavailableError{Reason: "migrating"}, false},
		{&ServiceUnavailableError{Reason: "not_initialized"}, true},
	} {
		if got := a.driversStarting(tc.err); got != tc.want {
			t.Errorf("driversStarting(%v) = %t, want %t", tc.err, got, tc.want)
		}
	}
}
