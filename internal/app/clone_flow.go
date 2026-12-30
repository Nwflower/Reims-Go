package app

import (
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// CloneVMCoW derives a VM through the source VM's owning driver.
func (a *App) CloneVMCoW(driverID, sourceName, cloneName string) error {
	svc, end, err := a.beginVMMutation()
	if err != nil {
		return err
	}
	defer end()
	_, err = a.cloneVM(svc, driverID, sourceName, cloneName)
	return err
}

func (a *App) cloneVM(svc *lifecycle.Service, driverID, sourceName, cloneName string) (driver.VMInfo, error) {
	ref := driver.VMRef{DriverID: driverID, Name: sourceName}
	w := vmstart.LineWriter(func(line string) { a.emitVMLogForDriver(driverID, cloneName, line) })
	cloned, err := svc.CloneCoWWithInfo(a.baseCtx(), ref, cloneName, w, w)
	if err != nil {
		return driver.VMInfo{}, err
	}
	a.wakePoll()
	a.emitStateChangedScope("vm")
	return cloned, nil
}
