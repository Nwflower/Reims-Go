package app

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestDataRootMigrationChecksLivePowerState(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	drv := &appSecondDriver{id: "test-driver", vms: []driver.VMInfo{{Name: "guest", Directory: t.TempDir()}}}
	a := newDisplayTestApp(t, drv)
	if _, _, err := (&App{cfg: a.cfg}).beginDataRootMigration(); err == nil {
		t.Fatal("migration with no driver inventory")
	}
	a.lastVMs = []driver.VMListItem{{Name: "guest", State: "stopped"}}
	for _, state := range []string{"running", "starting", "stopping", "suspended", "broken", "driver_unavailable"} {
		drv.vms[0].State = state
		_, _, err := a.beginDataRootMigration()
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" || !strings.Contains(err.Error(), "guest") {
			t.Fatalf("migration with %s guest: %v", state, err)
		}
	}
	drv.vms[0].State = "stopped"
	drv.listErr = errors.New("driver unavailable")
	if _, _, err := a.beginDataRootMigration(); !errors.Is(err, drv.listErr) {
		t.Fatalf("migration with incomplete list: %v", err)
	}
	drv.listErr = nil
	vms, release, err := a.beginDataRootMigration()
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
	releaseFirst, err := a.beginVMStart()
	if err != nil {
		t.Fatal(err)
	}
	releaseSecond, err := a.beginVMStart()
	releaseFirst()
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = a.beginDataRootMigration()
	releaseSecond()
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY" {
		t.Fatalf("migration overlapped a pending launch: %v", err)
	}
	_, release, err := a.beginDataRootMigration()
	if err != nil {
		t.Fatal(err)
	}
	release()
}
