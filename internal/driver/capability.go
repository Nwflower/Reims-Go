package driver

// driverSupportsCapability checks whether d declares cap. For Sidecar drivers
// capabilities must be declared explicitly; for legacy built-in drivers with an
// empty capability list, SupportsCapability retains backward compatibility.
func driverSupportsCapability(d Driver, capName string) bool {
	if d == nil {
		return false
	}
	if _, isSidecar := d.(*SidecarDriver); isSidecar {
		return HasCapability(d.Capabilities(), capName)
	}
	return SupportsCapability(d.Capabilities(), capName)
}

// SnapshotDriverOf returns d as a SnapshotDriver only when d implements the
// interface and declares CapSnapshot.
func SnapshotDriverOf(d Driver) (SnapshotDriver, bool) {
	sd, ok := d.(SnapshotDriver)
	if !ok || !driverSupportsCapability(d, CapSnapshot) {
		return nil, false
	}
	return sd, true
}

// CloneDriverOf returns d as a CloneDriver only when d implements the interface
// and declares CapCowClone.
func CloneDriverOf(d Driver) (CloneDriver, bool) {
	cd, ok := d.(CloneDriver)
	if !ok || !driverSupportsCapability(d, CapCowClone) {
		return nil, false
	}
	return cd, true
}

// DiskDriverOf returns d as a DiskDriver only when d implements the interface
// and declares CapResize.
func DiskDriverOf(d Driver) (DiskDriver, bool) {
	dd, ok := d.(DiskDriver)
	if !ok || !driverSupportsCapability(d, CapResize) {
		return nil, false
	}
	return dd, true
}

// DiskOptimizerOf gates optimization independently from resize for sidecars.
// Built-in drivers historically advertise both operations with CapResize.
func DiskOptimizerOf(d Driver) (DiskDriver, bool) {
	if _, sidecar := d.(*SidecarDriver); !sidecar {
		return DiskDriverOf(d)
	}
	disk, ok := d.(DiskDriver)
	if !ok || !driverSupportsCapability(d, CapDiskOptimize) {
		return nil, false
	}
	return disk, true
}

// SuspendDriverOf returns d as a SuspendDriver only when d implements the
// interface and (for sidecar drivers) declares CapSuspend.
func SuspendDriverOf(d Driver) (SuspendDriver, bool) {
	sd, ok := d.(SuspendDriver)
	if !ok {
		return nil, false
	}
	if _, isSidecar := d.(*SidecarDriver); isSidecar && !HasCapability(d.Capabilities(), CapSuspend) {
		return nil, false
	}
	return sd, true
}

// WindowDriverOf returns d as a WindowDriver only when d implements the
// interface and (for sidecar drivers) declares CapWindow.
func WindowDriverOf(d Driver) (WindowDriver, bool) {
	wd, ok := d.(WindowDriver)
	if !ok {
		return nil, false
	}
	if _, isSidecar := d.(*SidecarDriver); isSidecar && !HasCapability(d.Capabilities(), CapWindow) {
		return nil, false
	}
	return wd, true
}

// NativeDisplayDriverOf returns d as a NativeDisplayDriver only when d
// implements the interface and explicitly declares CapNativeDisplay (D3).
// Empty capability lists are never treated as supporting native display.
func NativeDisplayDriverOf(d Driver) (NativeDisplayDriver, bool) {
	if d == nil {
		return nil, false
	}
	nd, ok := d.(NativeDisplayDriver)
	if !ok || !HasCapability(d.Capabilities(), CapNativeDisplay) {
		return nil, false
	}
	return nd, true
}

// GracefulShutdownDriverOf returns d as a GracefulShutdownDriver only when d
// implements the interface and explicitly declares CapGracefulShutdown (D3).
// Empty capability lists are never treated as supporting graceful shutdown.
func GracefulShutdownDriverOf(d Driver) (GracefulShutdownDriver, bool) {
	if d == nil {
		return nil, false
	}
	gs, ok := d.(GracefulShutdownDriver)
	if !ok || !HasCapability(d.Capabilities(), CapGracefulShutdown) {
		return nil, false
	}
	return gs, true
}

// OptimizationAdvisorOf returns d as an OptimizationAdvisor only when d
// implements the interface and (for sidecar drivers) explicitly declares
// CapOptimizations.
func OptimizationAdvisorOf(d Driver) (OptimizationAdvisor, bool) {
	adv, ok := d.(OptimizationAdvisor)
	if !ok {
		return nil, false
	}
	if _, isSidecar := d.(*SidecarDriver); isSidecar && !HasCapability(d.Capabilities(), CapOptimizations) {
		return nil, false
	}
	return adv, true
}
