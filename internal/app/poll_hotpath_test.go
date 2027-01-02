package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/host/sessionoverlay"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func (a *App) recordVMList(rows []driver.VMListItem) vmListChange {
	sample, _ := observeInventory(a)
	return a.publishVMScan(vmsvc.Scan{Observation: sample, Rows: rows, Started: time.Now()})
}

func sessionPollFixture(t testing.TB) (*App, *countingPollDriver) {
	d := &countingPollDriver{appSecondDriver: appSecondDriver{id: "test.poll"}}
	a := newDisplayTestApp(t, d)
	a.ctx = t.Context()
	a.sessions.shuttingDown = true // Exercise window paths without installing native hooks.
	a.sessions.active = make(map[string]*agentSession)
	for i := range 100 {
		vm := driver.VMInfo{DriverID: d.id, Name: fmt.Sprintf("vm-%03d", i), State: "running"}
		d.vms = append(d.vms, vm)
		if i < 10 {
			key := vm.Ref().Key()
			a.sessions.active[key] = &agentSession{driverID: d.id, vmName: vm.Name, vmKey: key, startedAt: time.Now()}
		}
	}
	return a, d
}

func runSessionPoll(t testing.TB, a *App) {
	for _, s := range a.sessions.active {
		s.lastPIDProbeAt = time.Time{}
	}
	scan := scanInventory(a, context.Background())
	if scan.Err != nil {
		t.Fatal(scan.Err)
	}
	a.syncAgentSessionsOnPoll(a.publishVMScan(scan).live, scan.Started, scan.Observation)
}

func TestUnboundSessionPoll(t *testing.T) {
	a, d := sessionPollFixture(t)
	runSessionPoll(t, a)
	if d.lists != 1 {
		t.Fatalf("got %d inventory scans, want 1", d.lists)
	}
}

func BenchmarkUnboundSessionPoll10x100(b *testing.B) {
	a, d := sessionPollFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		runSessionPoll(b, a)
	}
	b.ReportMetric(float64(d.lists)/float64(b.N), "lists/op")
}

type statsCounter struct {
	appSecondDriver
	shows int
}

func (d *statsCounter) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	d.shows++
	return d.appSecondDriver.Show(ctx, name)
}

func TestHotVMStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &statsCounter{appSecondDriver: appSecondDriver{id: "test.stats"}}
		a := newDisplayTestApp(t, d)
		pid := 100
		row := driver.VMListItem{Name: "vm", DriverID: d.id, State: "running", PID: &pid, Dir: "first", Capabilities: []string{driver.CapHosted}}
		d.vms = []driver.VMInfo{{Name: row.Name, State: "stopped", DiskPath: t.TempDir() + "/missing.qcow2"}}
		check := func(id string, want int) {
			t.Helper()
			a.recordVMList([]driver.VMListItem{row})
			got, err := a.GetVMStats(id, row.Name)
			if err != nil || got.PID != *row.PID || got.Running != (row.State == "running") || d.shows != want {
				t.Fatalf("stats=%+v, err=%v, shows=%d, want %d", got, err, d.shows, want)
			}
		}
		check(d.id, 1)
		for i := range 20 {
			time.Sleep(3 * time.Second)
			check([]string{"", d.id}[i%2], 1)
		}
		next := 101
		row.PID = &next
		check(d.id, 2)
		row.Dir = "moved"
		check(d.id, 3)
		row.State = "stopped"
		check(d.id, 4)
		a.wakePoll()
		check(d.id, 5)
		time.Sleep(3 * time.Minute)
		check(d.id, 6)
		time.Sleep(time.Minute)
		if _, err := a.GetVMStats(d.id, row.Name); err != nil || d.shows != 7 {
			t.Fatalf("expired inventory shows=%d, err=%v", d.shows, err)
		}
	})
}

type blockingInventory struct {
	appSecondDriver
	calls  atomic.Int32
	resume chan struct{}
}

func (d *blockingInventory) List(ctx context.Context) ([]driver.VMInfo, error) {
	n := int(d.calls.Add(1))
	if n == 1 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-d.resume:
		}
	}
	return []driver.VMInfo{{Name: "vm", State: "running", PID: &n}}, nil
}

func TestInventorySharesReadersAndRejectsRetiredScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &blockingInventory{appSecondDriver: appSecondDriver{id: "test.block"}, resume: make(chan struct{})}
		a := newDisplayTestApp(t, d)
		a.sessions.active = map[string]*agentSession{vmKeyForDriver(d.id, "vm"): {}}
		done := make(chan uint32, 1)
		go func() { pid, _, _ := a.sessionPID(vmKeyForDriver(d.id, "vm"), d.id, "vm"); done <- pid }()
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() { _, err := a.polledVMs(ctx); errCh <- err }()
		synctest.Wait()
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) || d.calls.Load() != 1 {
			t.Fatalf("shared list: calls=%d err=%v", d.calls.Load(), err)
		}
		a.mu.Lock()
		a.shell.dataRootGen++
		a.mu.Unlock()
		rows, err := a.polledVMs(t.Context())
		if err != nil || len(rows) != 1 || rows[0].RunningPID() != 2 {
			t.Fatalf("new scan=%v err=%v", rows, err)
		}
		a.recordVMList(rows)
		close(d.resume)
		if pid := <-done; pid != 0 {
			t.Fatalf("retired scan bound PID %d", pid)
		}
		pid, _, _ := a.sessionPID(vmKeyForDriver(d.id, "vm"), d.id, "vm")
		if pid != 2 || d.calls.Load() != 2 {
			t.Fatalf("pid=%d lists=%d", pid, d.calls.Load())
		}
	})
}

func TestAdmissionReservesBeforeUnlockedIO(t *testing.T) {
	for _, mode := range []string{"update", "generation", "failure"} {
		t.Run(mode, func(t *testing.T) {
			a := &App{cfg: config.Default()}
			var drained chan struct{}
			released := false
			a.shell.core.AcquireVMMutation = func(root, owner string) (func(), error) {
				if !a.mu.TryLock() {
					t.Error("held App.mu across admission")
					return nil, config.ErrVMAdmissionFrozen
				}
				defer a.mu.Unlock()
				drained = a.vm.drained
				if a.vm.mutations != 1 || drained == nil {
					t.Error("missing reservation")
				}
				switch mode {
				case "update":
					a.shell.quitMode = mode
				case "generation":
					a.shell.dataRootGen++
				default:
					return nil, config.ErrVMAdmissionFrozen
				}
				return func() { released = true }, nil
			}
			ctx, end, err := a.beginVMCreate()
			if err == nil || ctx != nil || end != nil || a.vm.drained != nil || a.vm.mutations != 0 || a.vm.createCtx != nil || released != (mode != "failure") {
				t.Fatalf("failed rollback: err=%v count=%d released=%v", err, a.vm.mutations, released)
			}
			select {
			case <-drained:
			default:
				t.Fatal("reservation did not drain")
			}
		})
	}
}

func TestStateEventScopes(t *testing.T) {
	a := &App{}
	var got any
	a.shell.core.Events = contractUI{emit: func(name string, data ...any) {
		if name != "reims:state-changed" || len(data) != 1 {
			t.Fatalf("event %s %v", name, data)
		}
		got = data[0]
	}}
	a.emitStateChanged()
	if m, ok := got.(map[string]string); !ok || m["scope"] != "all" {
		t.Fatalf("full event=%v", got)
	}
	a.cfg, a.needsSetup = config.Default(), true
	if err := a.SetRuntimeChannel("stable"); err != nil {
		t.Fatal(err)
	}
	if m, ok := got.(map[string]string); !ok || m["scope"] != "runtime" {
		t.Fatalf("channel event=%v", got)
	}
	for _, scope := range []string{"vm", "plugins", "session", "runtime"} {
		a.emitStateChangedScope(scope)
		if m, ok := got.(map[string]string); !ok || m["scope"] != scope {
			t.Fatalf("scope=%v", got)
		}
	}
}

func TestStoppedTargetRemovedBeforeOverlayRefresh(t *testing.T) {
	for _, state := range []string{"stopped", "missing", "no-pid", "unavailable"} {
		t.Run(state, func(t *testing.T) {
			a := &App{cfg: config.Default(), ctx: t.Context()}
			mon := &recordingTargets{}
			a.sessions.overlay, a.sessions.takeoverMon = mon, mon
			a.sessions.active = map[string]*agentSession{}
			var rows []driver.VMListItem
			for i, name := range []string{"A", "B"} {
				pid := 11 * (i + 1)
				row := driver.VMListItem{DriverID: "test.bind", Name: name, State: "running", PID: &pid}
				key := vmKeyForDriver(row.DriverID, name)
				a.sessions.active[key] = &agentSession{vmKey: key, driverID: row.DriverID, vmName: name, pluginID: "test", takeoverPolicy: "lock"}
				rows = append(rows, row)
			}
			prior := a.recordVMList(rows)
			a.syncAgentSessionsOnPoll(prior.live, time.Now(), a.vm.observed)
			if !mon.rules[11].LockInput || !mon.rules[22].LockInput {
				t.Fatal("initial input locks missing")
			}
			next := append([]driver.VMListItem(nil), rows...)
			switch state {
			case "missing":
				next = next[1:]
			case "no-pid":
				next[0].PID = nil
			case "stopped":
				next[0].State = state
			}
			published, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				source, _ := observeInventory(a)
				if state == "unavailable" {
					a.recordVMListError(vmsvc.Scan{Observation: source, Err: errors.New("busy")})
					close(published)
					return
				}
				ch := a.publishVMScan(vmsvc.Scan{Observation: source, Rows: next})
				close(published)
				<-resume
				a.syncAgentSessionsOnPoll(ch.live, time.Now(), source)
			}()
			<-published
			if err := a.PauseAgentSession("test.bind", "B"); err != nil {
				t.Error(err)
			}
			before := mon.rules
			failed, _ := observeInventory(a)
			a.recordVMListError(vmsvc.Scan{Observation: failed, Err: errors.New("busy")})
			a.syncTakeoverTargets()
			close(resume)
			<-done
			for _, rules := range []map[uint32]host.TakeoverTarget{before, mon.rules} {
				if _, ok := rules[11]; ok != (state == "unavailable") || rules[22].LockInput {
					t.Errorf("rules=%+v", rules)
				}
			}
		})
	}
}

func TestLatePhaseReplyDoesNotAffectSuccessor(t *testing.T) {
	for _, state := range []string{"stopped", "missing", "replaced"} {
		for _, approved := range []bool{false, true} {
			for _, blocking := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/approved=%t/blocking=%t", state, approved, blocking), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						a := &App{cfg: config.Default()}
						vm := driver.VMInfo{DriverID: "test.phase", Name: "vm", State: "running"}
						key := phaseGrantKey{pluginID: "test", vmKey: vm.Ref().Key()}
						prompts := make(chan ConfirmPrompt, 1)
						a.confirm.emit = func(p ConfirmPrompt) { prompts <- p }
						result := make(chan error, 1)
						go func() {
							result <- a.authorizeProtectedPhase(t.Context(), nil, key.pluginID, vm, driver.PhaseInstaller, blocking, false)
						}()
						p := <-prompts
						synctest.Wait()
						if a.confirm.protectedPhaseInFlight[key] == 0 {
							t.Fatal("missing request token")
						}
						var rows []driver.VMListItem
						if state == "stopped" {
							rows = []driver.VMListItem{{DriverID: vm.DriverID, Name: vm.Name, State: state}}
						}
						a.trackVMPhaseTransitions(rows)
						if a.confirm.protectedPhaseInFlight[key] != 0 {
							t.Fatal("request survived stop/removal")
						}
						var successor uint64
						if state == "replaced" {
							var err error
							successor, err = reservePhasePrompt(a, key, nil, true)
							if err != nil {
								t.Fatal(err)
							}
						}
						canceled := false
						sess := &agentSession{vmKey: key.vmKey, pluginID: key.pluginID, cancel: func() { canceled = true }}
						a.sessions.active = map[string]*agentSession{key.vmKey: sess}
						if err := a.ResolveConfirmRequest(p.ID, approved, 30, true); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
						if err := <-result; err == nil {
							t.Fatal("obsolete request authorized")
						}
						if len(a.confirm.protectedPhaseGrants) != 0 || a.confirm.grantSeq != 0 || sess.phaseToken != 0 || canceled || a.sessions.active[key.vmKey] != sess || a.confirm.protectedPhaseInFlight[key] != successor {
							t.Fatalf("late answer changed successor: grants=%v canceled=%t token=%d", a.confirm.protectedPhaseGrants, canceled, a.confirm.protectedPhaseInFlight[key])
						}
					})
				})
			}
		}
	}
}

func (a *App) trackVMPhaseTransitions(vms []driver.VMListItem) {
	sample, _ := observeInventory(a)
	a.reconcilePhases(vmsvc.Scan{Observation: sample, Rows: vms})
}

func TestRecheckBypassesEarlierFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &blockingInventory{appSecondDriver: appSecondDriver{id: "test.restart"}, resume: make(chan struct{})}
		a := newDisplayTestApp(t, d)
		old := make(chan vmsvc.Scan, 1)
		go func() { old <- scanInventory(a, t.Context()) }()
		synctest.Wait()
		if d.calls.Load() != 1 {
			t.Fatal("first scan did not start")
		}
		fresh := make(chan vmsvc.Scan, 1)
		go func() { rows, err := recheckVMs(a, t.Context()); fresh <- vmsvc.Scan{Rows: rows, Err: err} }()
		synctest.Wait()
		close(d.resume)
		before, after := <-old, <-fresh
		if before.Err != nil || after.Err != nil || len(before.Rows) != 1 || len(after.Rows) != 1 || before.Rows[0].RunningPID() != 1 || after.Rows[0].RunningPID() != 2 {
			t.Fatalf("old=%+v fresh=%+v", before, after)
		}
	})
}

func TestRecheckRejectsConcurrentInvalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &blockingInventory{appSecondDriver: appSecondDriver{id: "test.invalidate"}, resume: make(chan struct{})}
		a := newDisplayTestApp(t, d)
		done := make(chan error, 1)
		go func() { _, err := recheckVMs(a, t.Context()); done <- err }()
		synctest.Wait()
		a.wakePoll()
		close(d.resume)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("stale recheck: %v", err)
		}
	})
}

type recordingTargets struct {
	rules  map[uint32]host.TakeoverTarget
	state  sessionoverlay.State
	writes int
}

func (m *recordingTargets) SetTargetRules(r map[uint32]host.TakeoverTarget) { m.rules = r; m.writes++ }
func (m *recordingTargets) Upsert(s sessionoverlay.State)                   { m.state = s }
func (*recordingTargets) Remove(string)                                     {}
func (*recordingTargets) Close()                                            {}

func TestAgentPublicationRejectsOlderPoll(t *testing.T) {
	for _, action := range []string{"bind", "pause", "repoll", "end"} {
		t.Run(action, func(t *testing.T) {
			a := &App{cfg: config.Default(), ctx: t.Context()}
			pid := 11
			row := driver.VMListItem{Name: "vm", DriverID: "test.bind", State: "running", PID: &pid}
			key := vmKeyForDriver(row.DriverID, row.Name)
			session := &agentSession{vmKey: key, driverID: row.DriverID, vmName: row.Name, pluginID: "test", takeoverPolicy: "lock"}
			mon := &recordingTargets{}
			a.sessions.active = map[string]*agentSession{key: session}
			a.sessions.overlay, a.sessions.takeoverMon = mon, mon
			sample, _ := observeInventory(a)
			ch := a.publishVMScan(vmsvc.Scan{Observation: sample, Rows: []driver.VMListItem{row}})
			a.syncAgentSessionsOnPoll(ch.live, time.Now(), sample)
			if !mon.rules[11].LockInput {
				t.Fatal("initial input lock missing")
			}
			ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				source, _ := observeInventory(a)
				old := a.publishVMScan(vmsvc.Scan{Observation: source, Rows: []driver.VMListItem{row}})
				views := a.activeAgentSessions()
				close(ready)
				<-resume
				renderSession(a, views[0], 11, false, false, source)
				applyTakeoverTargets(a, views, old.live, source, source.Order)
			}()
			<-ready
			switch action {
			case "end":
				a.sessions.mu.Lock()
				delete(a.sessions.active, key)
				a.sessions.mu.Unlock()
				a.syncTakeoverTargets()
			case "pause":
				if err := a.PauseAgentSession(row.DriverID, row.Name); err != nil {
					t.Error(err)
				}
			case "bind":
				newer, _ := observeInventory(a)
				a.bindAgentSessionPID(key, 22, newer)
			case "repoll":
				next := 22
				nextRow := row
				nextRow.PID = &next
				ch = a.recordVMList([]driver.VMListItem{nextRow})
				a.syncAgentSessionsOnPoll(ch.live, time.Now(), a.vm.observed)
			}
			writes := mon.writes
			close(resume)
			<-done
			if mon.writes != writes {
				t.Error("stale rules published")
			}
			if action == "end" {
				if len(mon.rules) != 0 {
					t.Fatal("ended session input restored")
				}
			} else if action == "pause" {
				if len(mon.rules) != 0 || !mon.state.CanResume {
					t.Fatalf("pause reverted: %+v", mon)
				}
			} else if session.lastOverlayPID != 22 || mon.state.PID != 22 || !mon.rules[22].LockInput || len(mon.rules) != 1 {
				t.Fatalf("binding reverted: pid=%d monitor=%+v", session.lastOverlayPID, mon)
			}
		})
	}
}

func TestPhaseGrantFirstObservationAndTokenFence(t *testing.T) {
	for _, state := range []string{"stopped", "suspended", "broken", "missing", "starting", "resuming"} {
		t.Run(state, func(t *testing.T) {
			a := &App{}
			key := vmKeyForDriver("test.phase", "vm")
			rows := []driver.VMListItem{{Name: "vm", DriverID: "test.phase", State: state}}
			starting := state == "starting" || state == "resuming"
			if starting {
				a.vm.transitions = map[string]string{key: state}
				rows[0].State = "stopped"
			}
			if state == "missing" {
				rows = nil
			}
			oldPrompt := phaseGrantKey{pluginID: "old.prompt", vmKey: key}
			newPrompt := phaseGrantKey{pluginID: "new.prompt", vmKey: key}
			a.confirm.inFlightSeq = 2
			a.confirm.protectedPhaseInFlight = map[phaseGrantKey]uint64{oldPrompt: 1, newPrompt: 2}
			for _, plugin := range []string{"original", "replacement"} {
				a.grantProtectedPhase(plugin, key, driver.PhaseInstaller, 0, true)
			}
			ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				source, _ := observeInventory(a)
				close(ready)
				<-resume
				a.reconcilePhases(vmsvc.Scan{Observation: source, Rows: rows})
			}()
			<-ready
			a.grantProtectedPhase("replacement", key, driver.PhaseInstaller, 0, true)
			newer, _ := a.lookupProtectedPhaseGrant("replacement", key)
			a.confirm.inFlightSeq++
			a.confirm.protectedPhaseInFlight[newPrompt] = a.confirm.inFlightSeq
			close(resume)
			<-done
			if _, ok := a.confirm.protectedPhaseInFlight[oldPrompt]; ok != starting || a.confirm.protectedPhaseInFlight[newPrompt] != 3 {
				t.Fatal("incorrect prompt revocation")
			}
			if _, ok := a.lookupProtectedPhaseGrant("original", key); ok != starting {
				t.Fatalf("original grant retained=%t", ok)
			}
			if got, ok := a.lookupProtectedPhaseGrant("replacement", key); !ok || got.token != newer.token {
				t.Fatal("replacement grant revoked")
			}
		})
	}
}

type blockingStats struct {
	appSecondDriver
	entered, resume chan struct{}
}

func (d *blockingStats) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	close(d.entered)
	<-d.resume
	return d.appSecondDriver.Show(ctx, name)
}

func TestStatsRejectsRetiredLoad(t *testing.T) {
	for _, mode := range []string{"cold", "warm"} {
		t.Run(mode, func(t *testing.T) {
			d := &blockingStats{appSecondDriver: appSecondDriver{id: "test.stats", vms: []driver.VMInfo{{Name: "vm"}}}, entered: make(chan struct{}), resume: make(chan struct{})}
			a := newDisplayTestApp(t, d)
			pid, next := 11, 22
			row := driver.VMListItem{DriverID: d.id, Name: "vm", State: "running", PID: &pid}
			if mode == "warm" {
				a.recordVMList([]driver.VMListItem{row})
			}
			done := make(chan error, 1)
			go func() { _, err := a.GetVMStats(d.id, "vm"); done <- err }()
			<-d.entered
			row.PID = &next
			a.recordVMList([]driver.VMListItem{row})
			close(d.resume)
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("stale stats: %v", err)
			}
		})
	}
}

func TestHotStatsRetriesDiskAndDetectsResize(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "test.img")
	d := &statsCounter{appSecondDriver: appSecondDriver{id: "test.disk", vms: []driver.VMInfo{{Name: "vm", DiskPath: disk}}}}
	a := newDisplayTestApp(t, d)
	a.recordVMList([]driver.VMListItem{{DriverID: d.id, Name: "vm", State: "stopped"}})
	for _, size := range []int{0, 1024, 2048} {
		if size > 0 {
			if err := os.WriteFile(disk, make([]byte, size), 0600); err != nil {
				t.Fatal(err)
			}
		}
		stats, err := a.GetVMStats(d.id, "vm")
		if err != nil || d.shows != 1 || stats.DiskVirtualBytes != uint64(size) {
			t.Fatalf("size=%d stats=%+v shows=%d err=%v", size, stats, d.shows, err)
		}
	}
}
