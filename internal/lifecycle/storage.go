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
	snapshots, ok := d.(driver.SnapshotDriver)
	if !ok {
		return nil, fmt.Errorf("driver %q does not support snapshots", d.ID())
	}
	return snapshots.ListSnapshots(ctx, vm.Name)
}

func (s *Service) RunSnapshot(ctx context.Context, ref driver.VMRef, operation, snapName string, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	snapshots, ok := d.(driver.SnapshotDriver)
	if !ok {
		return fmt.Errorf("driver %q does not support snapshots", d.ID())
	}
	return snapshots.RunSnapshot(ctx, vm.Name, operation, snapName, stdout, stderr)
}

func (s *Service) CloneCoW(ctx context.Context, ref driver.VMRef, cloneName string, stdout, stderr io.Writer) error {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return err
	}
	clones, ok := d.(driver.CloneDriver)
	if !ok {
		return fmt.Errorf("driver %q does not support CoW clones", d.ID())
	}
	return clones.CloneCoW(ctx, vm.Name, cloneName, stdout, stderr)
}

func (s *Service) ResizeDisk(ctx context.Context, ref driver.VMRef, newSize string, stdout, stderr io.Writer) (driver.DiskResizeResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskResizeResult{}, err
	}
	disks, ok := d.(driver.DiskDriver)
	if !ok {
		return driver.DiskResizeResult{}, fmt.Errorf("driver %q does not support disk resize", d.ID())
	}
	return disks.ResizeDisk(ctx, vm.Name, newSize, stdout, stderr)
}

func (s *Service) CompactDisk(ctx context.Context, ref driver.VMRef, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	disks, ok := d.(driver.DiskDriver)
	if !ok {
		return driver.DiskCompactResult{}, fmt.Errorf("driver %q does not support disk compaction", d.ID())
	}
	return disks.CompactDisk(ctx, vm.Name, stdout, stderr)
}

func (s *Service) OptimizeDisk(ctx context.Context, ref driver.VMRef, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	d, vm, err := s.Resolve(ctx, ref.DriverID, ref.Name)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	opt, ok := d.(driver.DiskOptimizer)
	if !ok {
		return driver.DiskCompactResult{}, fmt.Errorf("driver %q does not support disk optimization", d.ID())
	}
	return opt.OptimizeDisk(ctx, vm.Name, stdout, stderr)
}
