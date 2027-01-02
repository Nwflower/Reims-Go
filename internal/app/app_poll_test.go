package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

type slowPollDriver struct {
	appSecondDriver
	startsAt []time.Time
	cancel   context.CancelFunc
}

func (d *slowPollDriver) List(context.Context) ([]driver.VMInfo, error) {
	d.startsAt = append(d.startsAt, time.Now())
	if len(d.startsAt) == 1 {
		time.Sleep(2 * pollSteady)
	} else {
		d.cancel()
	}
	return nil, errors.New("slow listing failed")
}

func TestSlowVMPollWaitsFullInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		d := &slowPollDriver{appSecondDriver: appSecondDriver{id: "test.slow"}, cancel: cancel}
		p := vmPoller{a: newDisplayTestApp(t, d)}
		timer := time.NewTimer(pollBusy)
		defer timer.Stop()
		p.run(ctx, timer)
		if gap := d.startsAt[1].Sub(d.startsAt[0]) - 2*pollSteady; gap != pollSteady {
			t.Fatalf("idle time after slow tick = %s, want %s", gap, pollSteady)
		}
	})
}

// Run the production loop with no timer tick due. Only a pending wake can
// refresh subscriptions and publish a new interval.
func consumePollWake(t *testing.T, a *App) {
	t.Helper()
	if len(a.pollWake) == 0 {
		t.Fatal("missing inventory wake")
	}
	a.vm.pollInterval = 0
	ctx, cancel := context.WithCancel(t.Context())
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	p := vmPoller{a: a, guides: a.newGuideTracker()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx, timer)
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "poll after wake", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.vm.pollInterval > 0
	})
}

type countingPollDriver struct {
	appSecondDriver
	lists int
}

func (d *countingPollDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	d.lists++
	return d.appSecondDriver.List(ctx)
}

func TestIdlePollCacheFollowsInterval(t *testing.T) {
	d := &countingPollDriver{appSecondDriver: appSecondDriver{id: "test.idle"}}
	a := newDisplayTestApp(t, d)
	a.cfg.DataRoot = t.TempDir()
	a.pollWake = make(chan struct{}, 1)
	a.vm.dirs.Wake = a.wakePoll
	t.Cleanup(a.vm.dirs.Close)
	check := func(age time.Duration, want int) {
		t.Helper()
		a.vm.lastVMsAt = time.Now().Add(-age)
		if _, err := a.polledVMs(t.Context()); err != nil || d.lists != want {
			t.Fatalf("age %s: %d lists, want %d, err=%v", age, d.lists, want, err)
		}
	}
	a.wakePoll()
	consumePollWake(t, a)
	check(12*time.Second, 1)
	check(14*time.Second, 2)
	if runtime.GOOS != "windows" {
		return
	}
	for _, dir := range []string{"data/reims-ctl/vms", "data/stambha/vms", "vms", "linux", "android"} {
		if err := os.MkdirAll(filepath.Join(a.cfg.DataRoot, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	a.wakePoll()
	consumePollWake(t, a)
	check(14*time.Second, 3)
	check(32*time.Second, 3)
	check(34*time.Second, 4)
	a.vm.lastVMsAt = time.Now()
	a.wakePoll()
	if _, err := a.polledVMs(t.Context()); err != nil || d.lists != 5 {
		t.Fatalf("wake failed to invalidate cache: %d lists, err=%v", d.lists, err)
	}
}

func TestCompletedOverlaysUseCurrentPollIndex(t *testing.T) {
	a := &App{}
	a.sessions.completedOverlays = make(map[string]completedOverlayEntry)
	var rows []driver.VMListItem
	var keep []string
	for i := range 100 {
		id, name := fmt.Sprintf("test.driver.%d", i), "shared"
		key := vmKeyForDriver(id, name)
		pid := i + 1
		entry := completedOverlayEntry{driverID: id, vmName: name, pid: uint32(pid)}
		row := driver.VMListItem{DriverID: id, Name: name, State: "running", PID: &pid}
		switch i % 6 {
		case 0:
			keep = append(keep, key)
		case 1:
			entry.pid = 0
			keep = append(keep, key)
		case 2:
			entry.pid++
		case 3:
			row.State = "stopped"
		case 4:
			row.PID = nil
		case 5:
			a.sessions.completedOverlays[key] = entry
			continue
		}
		a.sessions.completedOverlays[key] = entry
		rows = append(rows, row)
	}
	change := a.recordVMList(rows)
	// A wake can invalidate the cache between recording and overlay cleanup.
	a.wakePoll()
	a.syncAgentSessionsOnPoll(change.live, time.Now(), a.vm.observed)
	if len(a.sessions.completedOverlays) != len(keep) {
		t.Fatalf("retained %d overlays, want %d", len(a.sessions.completedOverlays), len(keep))
	}
	for _, key := range keep {
		if !a.isCompletedOverlay(key) {
			t.Errorf("removed live overlay %q", key)
		}
	}
}

func TestStalePollDoesNotDismissNewerCompletedOverlay(t *testing.T) {
	a := &App{}
	const (
		drvID  = "test.driver"
		vmName = "restarted"
	)
	key := vmKeyForDriver(drvID, vmName)
	oldPID, newPID := 1001, 2002
	pollSampledAt := time.Now()
	change := a.recordVMList([]driver.VMListItem{{DriverID: drvID, Name: vmName, State: "running", PID: &oldPID}})

	// A concurrent restart finishes and creates a completed overlay after pollSampledAt.
	a.sessions.completedOverlays = map[string]completedOverlayEntry{
		key: {
			driverID:    drvID,
			vmName:      vmName,
			pid:         uint32(newPID),
			completedAt: pollSampledAt.Add(10 * time.Millisecond),
		},
	}
	a.syncAgentSessionsOnPoll(change.live, pollSampledAt, a.vm.observed)
	if !a.isCompletedOverlay(key) {
		t.Fatal("stale poll dismissed a completed overlay created after the poll sample")
	}

	// A newer poll that observes the VM stopped clears the overlay as expected.
	stopped := a.recordVMList([]driver.VMListItem{{DriverID: drvID, Name: vmName, State: "stopped"}})
	a.syncAgentSessionsOnPoll(stopped.live, pollSampledAt.Add(time.Second), a.vm.observed)
	if a.isCompletedOverlay(key) {
		t.Fatal("newer poll did not clear completed overlay for stopped VM")
	}
}

func TestPolledVMsReusesFreshPoll(t *testing.T) {
	pid := 42
	a := &App{pollWake: make(chan struct{}, 1)}
	a.vm.lastVMs = []reims.VMListItem{{Name: "m0", Dir: `D:\vms\m0`, PID: &pid, State: "running"}}
	a.vm.lastVMsAt = time.Now()

	vms, err := a.polledVMs(context.Background())
	if err != nil || len(vms) != 1 || vms[0].Name != "m0" {
		t.Fatalf("polledVMs = %+v, %v", vms, err)
	}
	vms[0].State = "stopped"
	if a.vm.lastVMs[0].State != "running" {
		t.Fatal("polledVMs must return a copy, not the cached slice")
	}
}

func TestPrunePinnedPIDs(t *testing.T) {
	runningPID, stoppedPID := 42, 43
	pinned := map[int]bool{runningPID: true, stoppedPID: true, 44: true}
	prunePinnedPIDs(pinned, []reims.VMListItem{
		{Name: "running", State: "running", PID: &runningPID},
		{Name: "stopped", State: "stopped", PID: &stoppedPID},
	})
	if len(pinned) != 1 || !pinned[runningPID] {
		t.Fatalf("pinned = %v, want only running PID %d", pinned, runningPID)
	}
}

func TestReleaseVMTypingDrainsAndRemovesQueue(t *testing.T) {
	const name = "typing-release-test"
	done := make(chan struct{})
	a := &App{}
	a.vm.typing.mu.Lock()
	ch := make(chan remoteTextItem)
	a.vm.typing.remoteQueues = map[string]chan remoteTextItem{vmKey(name): ch}
	a.vm.typing.lastHintAt = map[string]time.Time{vmKey(name): time.Now()}
	a.vm.typing.mu.Unlock()
	go func() {
		a.runRemoteTextQueue(vmKey(name), name, ch)
		close(done)
	}()
	a.releaseVMTyping(name)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("remote typing worker did not exit")
	}
	a.vm.typing.mu.Lock()
	defer a.vm.typing.mu.Unlock()
	if len(a.vm.typing.remoteQueues) != 0 || len(a.vm.typing.lastHintAt) != 0 || len(a.vm.typing.closing) != 0 {
		t.Fatal("typing state remains after VM release")
	}
}

func TestWakePollMarksStaleAndWakesOnce(t *testing.T) {
	a := &App{pollWake: make(chan struct{}, 1)}
	a.vm.lastVMsAt = time.Now()
	a.wakePoll()
	a.wakePoll() // a second wake while one is pending must not block
	if !a.vm.lastVMsAt.IsZero() {
		t.Fatal("wakePoll should mark the polled list stale")
	}
	select {
	case <-a.pollWake:
	default:
		t.Fatal("wakePoll should signal pollVMs")
	}
	select {
	case <-a.pollWake:
		t.Fatal("pending wakes should coalesce into one")
	default:
	}
}

func TestCachedVMPID(t *testing.T) {
	runningPID, stoppedPID, armPID := 4784, 9244, 9876
	a := &App{
		vm: vmInventoryController{lastVMs: []reims.VMListItem{
			{DriverID: driver.BuiltinStambhaDriverID, Name: "running-vm", State: "running", PID: &armPID},
			{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "running-vm", State: "running", PID: &runningPID},
			{DriverID: driver.BuiltinStambhaDriverID, Name: "stopped-vm", State: "running", PID: &armPID},
			{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "stopped-vm", State: "stopped", PID: &stoppedPID},
		}},
	}
	if got := a.cachedRunningVMPID(driver.BuiltinStambhaDriverID, "running-vm"); got != armPID {
		t.Fatalf("ARM PID = %d, want %d", got, armPID)
	}
	if got := runningPIDByName(a.vm.lastVMs, "running-vm"); got != runningPID {
		t.Fatalf("native window PID = %d, want %d", got, runningPID)
	}
	if got := a.cachedVMPID("running-vm"); got != runningPID {
		t.Fatalf("cachedVMPID(running-vm) = %d, want %d", got, runningPID)
	}
	if got := a.cachedVMPID("stopped-vm"); got != 0 {
		t.Fatalf("cachedVMPID(stopped-vm) = %d, want 0", got)
	}
	if got := a.cachedVMPID("missing-vm"); got != 0 {
		t.Fatalf("cachedVMPID(missing-vm) = %d, want 0", got)
	}
}

func TestNativeListRevokesGrantAfterRecovery(t *testing.T) {
	a, fixture := newDisplayCtlApp(t, displayCtlFixture{State: "running"}, true)
	dir := fixture().Dir
	key := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, displayFixtureVM)
	poll := func(want string) {
		t.Helper()
		vms, err := a.listVMsInternal(t.Context())
		if err != nil || len(vms) != 1 || vms[0].Phase != want {
			t.Fatalf("native list = %+v, %v, want phase %q", vms, err, want)
		}
		a.trackVMPhaseTransitions(vms)
	}
	startprep.WriteRecoveryMarker(dir, "on")
	poll(driver.PhaseRecovery)
	a.grantProtectedPhase("test.agent", key, driver.PhaseRecovery, 0, true)
	if _, ok := a.lookupProtectedPhaseGrant("test.agent", key); !ok {
		t.Fatal("missing recovery grant")
	}
	startprep.WriteRecoveryMarker(dir, "")
	poll(driver.PhaseNormal)
	if _, ok := a.lookupProtectedPhaseGrant("test.agent", key); ok {
		t.Fatal("grant survived recovery exit")
	}
}

func TestRecordVMListReportsWhatChanged(t *testing.T) {
	mac := driver.BuiltinReimsMacOSDriverID
	item := func(name, state string) driver.VMListItem {
		return driver.VMListItem{DriverID: mac, Name: name, State: state}
	}
	key := func(name string) string { return vmKeyForDriver(mac, name) }
	a := &App{
		vm: vmInventoryController{
			lastVMs:        []driver.VMListItem{item("gone", "running"), item("crashed", "running"), item("rebooting", "running"), item("kept", "running")},
			lastVMListErr:  errors.New("reims-ctl failed"),
			transitions:    map[string]string{key("rebooting"): "starting", key("new"): "starting"},
			pendingChanges: map[string][]PendingChange{},
			procSamples:    map[string]host.ProcessSample{key("old-proc"): {}, key("kept"): {}},
		},
	}
	change := a.recordVMList([]driver.VMListItem{item("crashed", "stopped"), item("rebooting", "stopped"), item("kept", "running"), item("new", "running")})

	if !change.recovered || a.vm.lastVMListErr != nil {
		t.Error("a good listing after a failed one must count as recovered")
	}
	if len(change.removed) != 2 {
		t.Errorf("removed = %v, want gone and old-proc", change.removed)
	}
	if _, ok := a.vm.procSamples[key("old-proc")]; ok || len(a.vm.procSamples) != 1 {
		t.Errorf("procSamples = %v, want only kept", a.vm.procSamples)
	}
	// "rebooting" is down only because it is being started again.
	if !slices.Equal(change.stoppedBridges, []string{"crashed"}) {
		t.Errorf("stoppedBridges = %v, want crashed", change.stoppedBridges)
	}
	if _, ok := a.vm.transitions[key("new")]; ok {
		t.Error("a running VM must not stay in the starting transition")
	}
	if a.vm.transitions[key("rebooting")] != "starting" {
		t.Error("an unfinished transition must be kept")
	}
}
