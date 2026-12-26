package app

import (
	"errors"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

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
