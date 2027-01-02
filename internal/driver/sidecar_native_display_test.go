package driver

import (
	"context"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
)

type emptyCapsBuiltinDriver struct {
	Driver
}

func (emptyCapsBuiltinDriver) Capabilities() []string { return nil }
func (emptyCapsBuiltinDriver) DisplayState(context.Context, string) (NativeDisplayState, error) {
	return NativeDisplayState{}, nil
}
func (emptyCapsBuiltinDriver) SetFullscreen(context.Context, string, bool) (bool, error) {
	return false, nil
}
func (emptyCapsBuiltinDriver) FocusDisplay(context.Context, string) error { return nil }
func (emptyCapsBuiltinDriver) RequestGracefulShutdown(context.Context, string, time.Duration) error {
	return nil
}
func (emptyCapsBuiltinDriver) ForceStop(context.Context, string, uint64) error { return nil }

func TestSidecarDriverNormalizePreservesCapHostedAndCapabilityGates(t *testing.T) {
	pid := 1234
	d := NewSidecarDriver(plugin.GuestDriverContribution{
		ID:           "ext.hosted.test",
		Capabilities: []string{CapHosted, CapNativeDisplay},
	}, nil).(*SidecarDriver)

	vm := VMInfo{
		Name:         "vm1",
		PID:          &pid,
		Capabilities: []string{CapNativeDisplay}, // maliciously omits CapHosted
	}
	d.normalize(&vm)
	if !HasCapability(vm.Capabilities, CapHosted) {
		t.Fatalf("normalize allowed instance to strip CapHosted: %v", vm.Capabilities)
	}
	if vm.PID != nil {
		t.Fatalf("normalize kept non-nil PID %d on CapHosted VM", *vm.PID)
	}

	// Legacy sidecar without CapGracefulShutdown must NOT satisfy GracefulShutdownDriverOf.
	if _, ok := GracefulShutdownDriverOf(d); ok {
		t.Fatal("GracefulShutdownDriverOf succeeded for sidecar missing CapGracefulShutdown")
	}
	if _, ok := NativeDisplayDriverOf(d); !ok {
		t.Fatal("NativeDisplayDriverOf failed for sidecar declaring CapNativeDisplay")
	}

	// Even built-in drivers with empty Capabilities() MUST NOT pass explicit gates.
	empty := emptyCapsBuiltinDriver{}
	if _, ok := NativeDisplayDriverOf(empty); ok {
		t.Fatal("NativeDisplayDriverOf must reject empty capability list")
	}
	if _, ok := GracefulShutdownDriverOf(empty); ok {
		t.Fatal("GracefulShutdownDriverOf must reject empty capability list")
	}
}
