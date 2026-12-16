package app

import (
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestColdRebootWatcherPinsLocationUntilShutdown(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	qmp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer qmp.Close()
	a := &App{cfg: config.Default(), vm: vmInventoryController{rebootWatchers: make(map[string]rebootWatcherEntry)}}
	a.watchWin10ColdReboot("guest", qmp.Addr().String())
	defer a.cancelRebootWatcher("guest")
	lock := func() error {
		release, err := config.LockForMigration(i18n.EnUS)
		if err == nil {
			release()
		}
		return err
	}
	var busy *i18n.CodedError
	if err := lock(); !errors.As(err, &busy) || busy.Code != "E_DATAROOT_BUSY" {
		t.Fatalf("migration while waiting for shutdown reason: %v", err)
	}
	// Closing the monitor connection represents a guest that exited without rebooting.
	conn, err := qmp.Accept()
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if err := lock(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("migration after monitor exit: %v", err)
		}
	}
}

func TestDataRootMigrationChecksLivePowerState(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	drv := &appSecondDriver{id: "test-driver", vms: []driver.VMInfo{{Name: "guest", Directory: t.TempDir()}}}
	a := newDisplayTestApp(t, drv)
	a.cfg.DataRoot = t.TempDir()
	target := t.TempDir()
	if _, _, err := (&App{cfg: a.cfg}).beginDataRootMigration(target); err == nil {
		t.Fatal("migration with no driver inventory")
	}
	a.vm.lastVMs = []driver.VMListItem{{Name: "guest", State: "stopped"}}
	for _, state := range []string{"running", "starting", "stopping", "suspended", "broken", "driver_unavailable"} {
		drv.vms[0].State = state
		_, _, err := a.beginDataRootMigration(target)
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" || !strings.Contains(err.Error(), "guest") {
			t.Fatalf("migration with %s guest: %v", state, err)
		}
	}
	drv.vms[0].State = "stopped"
	drv.listErr = errors.New("driver unavailable")
	if _, _, err := a.beginDataRootMigration(target); !errors.Is(err, drv.listErr) {
		t.Fatalf("migration with incomplete list: %v", err)
	}
	drv.listErr = nil
	vms, release, err := a.beginDataRootMigration(target)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if len(vms) != 1 || vms[0].Directory != drv.vms[0].Directory {
		t.Fatalf("checked instances: %+v", vms)
	}
	for _, launch := range []func(string, string) error{a.StartVM, a.ResumeVM, a.RestartVM} {
		var coded *i18n.CodedError
		if err := launch(drv.id, "guest"); !errors.As(err, &coded) || coded.Code != "E_DATAROOT_MIGRATING" {
			t.Fatalf("launch during migration: %v", err)
		}
	}
}

func TestPendingStartsExcludeMigration(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	a := newDisplayTestApp(t, &appSecondDriver{id: "test-driver"})
	a.cfg.DataRoot = t.TempDir()
	target := t.TempDir()
	releaseFirst, err := a.beginVMStart()
	if err != nil {
		t.Fatal(err)
	}
	releaseSecond, err := a.beginVMStart()
	releaseFirst()
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = a.beginDataRootMigration(target)
	releaseSecond()
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY" {
		t.Fatalf("migration overlapped a pending launch: %v", err)
	}
	_, release, err := a.beginDataRootMigration(target)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
