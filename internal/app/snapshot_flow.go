package app

import (
	"fmt"

	"github.com/Nwflower/reims-go/internal/driver"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// ListSnapshots returns all driver-owned restore points for a VM, newest first.
func (a *App) ListSnapshots(driverID, name string) ([]driver.DiskSnapshot, error) {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return nil, err
	}
	return svc.ListSnapshots(a.baseCtx(), driver.VMRef{DriverID: driverID, Name: name})
}

func (a *App) CreateSnapshot(driverID, name, snapName string) error {
	return a.runSnapshotOp(driverID, name, "create", snapName, "Created restore point")
}
func (a *App) RestoreSnapshot(driverID, name, snapName string) error {
	return a.runSnapshotOp(driverID, name, "restore", snapName, "Restored restore point")
}
func (a *App) DeleteSnapshot(driverID, name, snapName string) error {
	return a.runSnapshotOp(driverID, name, "delete", snapName, "Deleted restore point")
}

func (a *App) runSnapshotOp(driverID, name, operation, snapName, verb string) error {
	cleanSnap, err := vmsvc.ValidateSnapshotName(a.locale(), snapName)
	if err != nil {
		return err
	}
	svc, release, err := a.beginVMMutation()
	if err != nil {
		return err
	}
	defer release()
	ref := driver.VMRef{DriverID: driverID, Name: name}
	w := vmstart.LineWriter(func(line string) { a.emitVMLogForDriver(driverID, name, line) })
	if err := svc.RunSnapshot(a.baseCtx(), ref, operation, cleanSnap, w, w); err != nil {
		return err
	}
	a.emitVMLogForDriver(driverID, name, fmt.Sprintf("%s %q", verb, cleanSnap))
	a.wakePoll()
	a.emitStateChangedScope("vm")
	return nil
}
