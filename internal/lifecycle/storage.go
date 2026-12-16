package lifecycle

import (
	"context"
	"fmt"
	"io"

	"github.com/Nwflower/reims-go/internal/driver"
)

func (s *Service) ListSnapshots(ctx context.Context, ref driver.VMRef) ([]driver.DiskSnapshot, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return nil, err
	}
	snapshots, ok := driver.SnapshotDriverOf(d)
	if !ok || !driver.HasCapability(vm.Capabilities, driver.CapSnapshot) {
		return nil, fmt.Errorf("driver %q does not support snapshots", d.ID())
	}
	return snapshots.ListSnapshots(ctx, vm.Name)
}

func (s *Service) RunSnapshot(ctx context.Context, ref driver.VMRef, operation, snapName string, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	snapshots, ok := driver.SnapshotDriverOf(d)
	if !ok || !driver.HasCapability(vm.Capabilities, driver.CapSnapshot) {
		return fmt.Errorf("driver %q does not support snapshots", d.ID())
	}
	return snapshots.RunSnapshot(ctx, vm.Name, operation, snapName, stdout, stderr)
}

func (s *Service) CloneCoW(ctx context.Context, ref driver.VMRef, cloneName string, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	clones, ok := driver.CloneDriverOf(d)
	if !ok || !driver.HasCapability(vm.Capabilities, driver.CapCowClone) {
		return fmt.Errorf("driver %q does not support CoW clones", d.ID())
	}
	return clones.CloneCoW(ctx, vm.Name, cloneName, stdout, stderr)
}

func (s *Service) CloneCoWWithInfo(ctx context.Context, ref driver.VMRef, cloneName string, stdout, stderr io.Writer) (driver.VMInfo, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if _, ok := driver.CloneDriverOf(d); !ok {
		return driver.VMInfo{}, fmt.Errorf("driver %q does not support CoW clones", d.ID())
	}
	var cloned driver.VMInfo
	if resultDriver, ok := driver.CloneResultDriverOf(d); ok {
		cloned, err = resultDriver.CloneCoWWithInfo(ctx, vm.Name, cloneName, stdout, stderr)
	} else {
		err = s.CloneCoW(ctx, vm.Ref(), cloneName, stdout, stderr)
		cloned = driver.VMInfo{Name: cloneName, DriverID: d.ID()}
	}
	if err != nil {
		return driver.VMInfo{}, err
	}
	cloned.DriverID = d.ID()
	return cloned, nil
}

func (s *Service) ResizeDisk(ctx context.Context, ref driver.VMRef, newSize string, stdout, stderr io.Writer) (driver.DiskResizeResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskResizeResult{}, err
	}
	disks, ok := driver.DiskDriverOf(d)
	if !ok || !driver.HasCapability(vm.Capabilities, driver.CapResize) {
		return driver.DiskResizeResult{}, fmt.Errorf("driver %q does not support disk resize", d.ID())
	}
	return disks.ResizeDisk(ctx, vm.Name, newSize, stdout, stderr)
}

func (s *Service) CompactDisk(ctx context.Context, ref driver.VMRef, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	disks, ok := driver.DiskDriverOf(d)
	if !ok || !driver.HasCapability(vm.Capabilities, driver.CapResize) {
		return driver.DiskCompactResult{}, fmt.Errorf("driver %q does not support disk compaction", d.ID())
	}
	return disks.CompactDisk(ctx, vm.Name, stdout, stderr)
}

func (s *Service) OptimizeDisk(ctx context.Context, ref driver.VMRef, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	opt, ok := driver.DiskOptimizerOf(d)
	if !ok {
		return driver.DiskCompactResult{}, fmt.Errorf("driver %q does not support disk optimization", d.ID())
	}
	return opt.OptimizeDisk(ctx, vm.Name, stdout, stderr)
}
