package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperBrokerProc acts as a lightweight managed child process when
// REIMS_TEST_BROKER_PROC=sleep is set.
func TestHelperBrokerProc(t *testing.T) {
	if os.Getenv("REIMS_TEST_BROKER_PROC") != "sleep" {
		return
	}
	stop := os.Getenv("REIMS_TEST_BROKER_STOP")
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(stop); err == nil {
			os.Exit(0)
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Exit(4)
}

type pidReuseFixture struct {
	broker *Broker
	exe    string
	stop   string
	exited chan string
}

func newPIDReuseFixture(t *testing.T) *pidReuseFixture {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil)
	defs := []struct {
		pluginID string
		driverID string
	}{
		{pluginID: "test.pidreuse.old", driverID: "test.driver.old"},
		{pluginID: "test.pidreuse.new", driverID: "test.driver.new"},
	}
	for _, d := range defs {
		if err := reg.Register(PluginDef{
			Manifest: Manifest{
				ID:          d.pluginID,
				Version:     "1.0.0",
				Name:        LocalizedText{EnUS: d.pluginID},
				Permissions: []string{"driver:vm", "process:spawn", "vm:control"},
				Contributes: Contributes{
					GuestDrivers: []GuestDriverContribution{{
						ID:          d.driverID,
						Name:        LocalizedText{EnUS: d.driverID},
						RuntimeKind: "external",
					}},
				},
			},
			Source:   SourceBuiltin,
			Desired:  true,
			Activate: func(context.Context, *Scope) error { return nil },
		}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Reconcile(context.Background())

	broker := NewBroker(NewPluginsLayout(t.TempDir()), reg, nil)
	exited := make(chan string, 8)
	broker.SetVMExitHandler(func(driverID, vmName string) {
		exited <- driverID + "/" + vmName
	})
	stop := filepath.Join(t.TempDir(), "stop")
	t.Cleanup(func() { _ = os.WriteFile(stop, nil, 0o644) })

	return &pidReuseFixture{
		broker: broker,
		exe:    exe,
		stop:   stop,
		exited: exited,
	}
}

func (f *pidReuseFixture) waitExit(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-f.exited:
		if got != want {
			t.Fatalf("exit handler fired for %q, want %q", got, want)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s to exit", want)
	}
}

func isChanClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestFinishManagedProcessPreservesReusedPID(t *testing.T) {
	f := newPIDReuseFixture(t)
	const pid = 42424

	oldRefKey := vmRefMapKey("test.driver.old", "old-vm")
	newRefKey := vmRefMapKey("test.driver.new", "new-vm")

	oldMP := &ManagedProcess{
		PID:      pid,
		PluginID: "test.pidreuse.old",
		VMName:   "old-vm",
		DriverID: "test.driver.old",
		done:     make(chan struct{}),
	}
	newMP := &ManagedProcess{
		PID:      pid,
		PluginID: "test.pidreuse.new",
		VMName:   "new-vm",
		DriverID: "test.driver.new",
		done:     make(chan struct{}),
	}

	// Simulate OS PID reuse: newMP has already replaced oldMP in b.procs[pid]
	// while oldMP was still draining its job before cleanup.
	f.broker.mu.Lock()
	f.broker.procs[pid] = newMP
	f.broker.procsByRef[oldRefKey] = oldMP
	f.broker.procsByRef[newRefKey] = newMP
	f.broker.mu.Unlock()

	f.broker.finishManagedProcess(oldMP, oldRefKey)

	if !isChanClosed(oldMP.done) {
		t.Fatal("oldMP.done was not closed")
	}
	f.broker.mu.Lock()
	gotProc := f.broker.procs[pid]
	gotOldRef := f.broker.procsByRef[oldRefKey]
	gotNewRef := f.broker.procsByRef[newRefKey]
	f.broker.mu.Unlock()

	if gotProc != newMP {
		t.Fatalf("b.procs[%d] = %p, want %p", pid, gotProc, newMP)
	}
	if gotOldRef != nil {
		t.Fatalf("b.procsByRef[%q] = %p, want nil", oldRefKey, gotOldRef)
	}
	if gotNewRef != newMP {
		t.Fatalf("b.procsByRef[%q] = %p, want %p", newRefKey, gotNewRef, newMP)
	}
	if !f.broker.IsManagedProcessRunning(pid) {
		t.Fatal("IsManagedProcessRunning(pid) = false after PID reuse, want true")
	}
	if !f.broker.IsManagedProcessRunningForPlugin("test.pidreuse.new", pid) {
		t.Fatal("IsManagedProcessRunningForPlugin(new, pid) = false, want true")
	}
	if f.broker.IsManagedProcessRunningForPlugin("test.pidreuse.old", pid) {
		t.Fatal("IsManagedProcessRunningForPlugin(old, pid) = true, want false")
	}
	err := f.broker.StopManagedVMProcess("test.pidreuse.old", pid)
	if err == nil || !strings.Contains(err.Error(), "not owned by plugin") {
		t.Fatalf("StopManagedVMProcess(old, pid) = %v, want error containing %q", err, "not owned by plugin")
	}
	f.waitExit(t, "test.driver.old/old-vm")

	f.broker.finishManagedProcess(newMP, newRefKey)

	f.broker.mu.Lock()
	gotProcAfter := f.broker.procs[pid]
	gotNewRefAfter := f.broker.procsByRef[newRefKey]
	f.broker.mu.Unlock()

	if gotProcAfter != nil {
		t.Fatalf("b.procs[%d] = %p after newMP exit, want nil", pid, gotProcAfter)
	}
	if gotNewRefAfter != nil {
		t.Fatalf("b.procsByRef[%q] = %p after newMP exit, want nil", newRefKey, gotNewRefAfter)
	}
	if f.broker.IsManagedProcessRunning(pid) {
		t.Fatal("IsManagedProcessRunning(pid) = true after newMP exit, want false")
	}
	f.waitExit(t, "test.driver.new/new-vm")
}

func TestFinishManagedProcessDeletesOwnPID(t *testing.T) {
	f := newPIDReuseFixture(t)
	const pid = 51515
	refKey := vmRefMapKey("test.driver.old", "solo-vm")
	mp := &ManagedProcess{
		PID:      pid,
		PluginID: "test.pidreuse.old",
		VMName:   "solo-vm",
		DriverID: "test.driver.old",
		done:     make(chan struct{}),
	}

	f.broker.mu.Lock()
	f.broker.procs[pid] = mp
	f.broker.procsByRef[refKey] = mp
	f.broker.mu.Unlock()

	f.broker.finishManagedProcess(mp, refKey)

	if !isChanClosed(mp.done) {
		t.Fatal("mp.done was not closed")
	}
	f.broker.mu.Lock()
	gotProc := f.broker.procs[pid]
	gotRef := f.broker.procsByRef[refKey]
	f.broker.mu.Unlock()

	if gotProc != nil {
		t.Fatalf("b.procs[%d] = %p, want nil", pid, gotProc)
	}
	if gotRef != nil {
		t.Fatalf("b.procsByRef[%q] = %p, want nil", refKey, gotRef)
	}
	if f.broker.IsManagedProcessRunning(pid) {
		t.Fatal("IsManagedProcessRunning(pid) = true, want false")
	}
	f.waitExit(t, "test.driver.old/solo-vm")
}

func TestSpawnExitGoroutinePreservesReusedPID(t *testing.T) {
	f := newPIDReuseFixture(t)
	oldRef := VMRef{DriverID: "test.driver.old", Name: "old-vm"}
	pid, err := f.broker.SpawnManagedVMProcessWithRef(
		context.Background(),
		"test.pidreuse.old",
		oldRef,
		f.exe,
		[]string{"-test.run=^TestHelperBrokerProc$"},
		"",
		[]string{"REIMS_TEST_BROKER_PROC=sleep", "REIMS_TEST_BROKER_STOP=" + f.stop},
	)
	if err != nil {
		t.Skipf("cannot spawn a detached process in this environment: %v", err)
	}

	newRefKey := vmRefMapKey("test.driver.new", "new-vm")
	newMP := &ManagedProcess{
		PID:      pid,
		PluginID: "test.pidreuse.new",
		VMName:   "new-vm",
		DriverID: "test.driver.new",
		done:     make(chan struct{}),
	}
	f.broker.mu.Lock()
	f.broker.procs[pid] = newMP
	f.broker.procsByRef[newRefKey] = newMP
	f.broker.mu.Unlock()

	if err := os.WriteFile(f.stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.waitExit(t, "test.driver.old/old-vm")

	if !f.broker.IsManagedProcessRunning(pid) {
		t.Fatal("IsManagedProcessRunning(pid) = false after old process exit, want true")
	}
	if !f.broker.IsManagedProcessRunningForPlugin("test.pidreuse.new", pid) {
		t.Fatal("IsManagedProcessRunningForPlugin(new, pid) = false, want true")
	}
	if f.broker.IsManagedVMRunning("test.driver.old", "old-vm") {
		t.Fatal("IsManagedVMRunning(old) = true after old process exit, want false")
	}
	f.broker.mu.Lock()
	gotProc := f.broker.procs[pid]
	f.broker.mu.Unlock()
	if gotProc != newMP {
		t.Fatalf("b.procs[%d] = %p, want %p", pid, gotProc, newMP)
	}

	f.broker.finishManagedProcess(newMP, newRefKey)
	if f.broker.IsManagedProcessRunning(pid) {
		t.Fatal("IsManagedProcessRunning(pid) = true after newMP cleanup, want false")
	}
}
