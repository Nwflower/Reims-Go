package macosdriver

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestSuspendProbeCachesAndInvalidates(t *testing.T) {
	var c suspendCache
	var calls atomic.Int32
	key := suspendIdentity{commit: "build1", dll: "gpu", size: 10}
	blocked := make(chan struct{})
	defer close(blocked)
	probe := func(ctx context.Context) bool {
		calls.Add(1)
		select {
		case <-blocked:
		case <-ctx.Done():
		}
		return true
	}
	for range 20 {
		if c.lookup("", key, probe) {
			t.Fatal("pending probe enabled suspend")
		}
	}
	waitFor := func(f func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for !f() {
			if time.Now().After(deadline) {
				t.Fatal("probe not completed")
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitFor(func() bool { return calls.Load() > 0 })
	if calls.Load() != 1 {
		t.Fatal("polling spawned duplicate probes")
	}
	key.modified++
	allow := func(context.Context) bool { calls.Add(1); return true }
	waitFor(func() bool { return c.lookup("", key, allow) })
	for range 10 {
		if !c.lookup("", key, allow) {
			t.Fatal("lost cached result")
		}
	}
	if calls.Load() != 2 {
		t.Fatal("library replacement did not cause exactly one new probe")
	}
	key.commit = "build2"
	if c.lookup("", key, func(context.Context) bool { return false }) {
		t.Fatal("runtime change reused support")
	}
	key.pid, key.created = 9, 10
	waitFor(func() bool { return c.lookup("pipe", key, allow) })
	key.created++
	if c.lookup("pipe", key, func(context.Context) bool { return false }) {
		t.Fatal("reused PID inherited support")
	}
}

func TestFyRunSuspendAndResumeCapabilitiesAreIndependent(t *testing.T) {
	d := &ReimsMacOSDriver{fyRun: true}
	active := rt.Installed{Dir: t.TempDir(), Manifest: rt.Manifest{Kind: rt.FyRunKind, Capabilities: []string{rt.FyRunMacOSCapability, "vm-suspend"}}}
	det := reims.VMDetail{Kind: "q35-x86_64", Directory: t.TempDir(), State: "running"}
	if driver.HasCapability(d.vmCapabilities(active, det, &fyrun.RuntimeState{PID: 1}), driver.CapSuspend) {
		t.Fatal("manifest enabled unsupported suspend")
	}
	det.State = "suspended"
	det.SuspendInfo = &reims.SuspendInfo{VMStateSize: 10}
	caps := d.vmCapabilities(active, det, nil)
	if driver.HasCapability(caps, driver.CapSuspend) || !driver.HasCapability(caps, driver.CapResume) {
		t.Fatalf("saved state unavailable: %v", caps)
	}
}
