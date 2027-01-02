package app

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type fakeInstallSupervisorDriver struct {
	mu             sync.Mutex
	id             string
	vms            []driver.VMInfo
	needsCont      bool
	needsAuto      bool
	starts         int
	stops          int
	deletes        int
	superviseCalls atomic.Int32
	superviseFn    func(ctx context.Context, name string, opts driver.SuperviseOptions) error
}

var (
	_ driver.Driver            = (*fakeInstallSupervisorDriver)(nil)
	_ driver.InstallSupervisor = (*fakeInstallSupervisorDriver)(nil)
)

func (d *fakeInstallSupervisorDriver) ID() string { return d.id }
func (d *fakeInstallSupervisorDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{EnUS: d.id}
}
func (d *fakeInstallSupervisorDriver) RuntimeKind() string     { return "test-stambha" }
func (d *fakeInstallSupervisorDriver) RuntimeAPIRange() string { return "^0.1.0" }
func (d *fakeInstallSupervisorDriver) Capabilities() []string  { return []string{driver.CapHosted} }
func (d *fakeInstallSupervisorDriver) CreateSchema() *plugin.SettingsSchema {
	return nil
}
func (d *fakeInstallSupervisorDriver) SettingsSchema() *plugin.SettingsSchema {
	return nil
}

func (d *fakeInstallSupervisorDriver) List(context.Context) ([]driver.VMInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]driver.VMInfo, len(d.vms))
	copy(out, d.vms)
	return out, nil
}

func (d *fakeInstallSupervisorDriver) Show(_ context.Context, name string) (driver.VMInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, vm := range d.vms {
		if vm.Name == name {
			return vm, nil
		}
	}
	return driver.VMInfo{}, os.ErrNotExist
}

func (d *fakeInstallSupervisorDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}

func (d *fakeInstallSupervisorDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}

func (d *fakeInstallSupervisorDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}

func (d *fakeInstallSupervisorDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	return nil
}

func (d *fakeInstallSupervisorDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	d.mu.Lock()
	d.starts++
	pid := os.Getpid()
	for i := range d.vms {
		d.vms[i].State = "running"
		d.vms[i].PID = &pid
	}
	d.mu.Unlock()
	return driver.StartResult{}, nil
}

func (d *fakeInstallSupervisorDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	d.mu.Lock()
	d.stops++
	for i := range d.vms {
		d.vms[i].State = "stopped"
		d.vms[i].PID = nil
	}
	d.mu.Unlock()
	return nil
}

func (d *fakeInstallSupervisorDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	d.mu.Lock()
	d.deletes++
	d.vms = nil
	d.mu.Unlock()
	return nil
}

func (d *fakeInstallSupervisorDriver) NeedsContinuation(string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.needsCont, nil
}

func (d *fakeInstallSupervisorDriver) NeedsAutoContinue(string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.needsAuto, nil
}

func (d *fakeInstallSupervisorDriver) SuperviseInstall(ctx context.Context, name string, opts driver.SuperviseOptions) error {
	d.superviseCalls.Add(1)
	d.mu.Lock()
	fn := d.superviseFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, name, opts)
	}
	return nil
}

func newFakeInstallSupervisorApp(t *testing.T, drv *fakeInstallSupervisorDriver) (*App, *vmPoller) {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.stambha", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.id, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		driverRouter: router,
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
		vm: vmInventoryController{
			transitions:        make(map[string]string),
			pendingChanges:     make(map[string][]PendingChange),
			rebootWatchers:     make(map[string]rebootWatcherEntry),
			installSupervisors: make(map[string]rebootWatcherEntry),
			procSamples:        make(map[string]host.ProcessSample),
		},
		pollWake: make(chan struct{}, 1),
	}
	p := &vmPoller{
		a:           a,
		pinned:      make(map[int]bool),
		exitWatched: make(map[int]bool),
		guides:      a.newGuideTracker(),
	}
	return a, p
}

func waitSupervisorRegisteredCount(t *testing.T, a *App, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		got := len(a.vm.installSupervisors)
		a.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.mu.Lock()
	got := len(a.vm.installSupervisors)
	a.mu.Unlock()
	t.Fatalf("registered install supervisors = %d, want %d", got, want)
}

func TestStambhaWizardRecognizesBuiltInDriver(t *testing.T) {
	a, _ := newFakeInstallSupervisorApp(t, &fakeInstallSupervisorDriver{id: driver.BuiltinStambhaDriverID})
	for _, d := range a.ListDrivers() {
		if d.ID == driver.BuiltinStambhaDriverID && d.Builtin {
			return
		}
	}
	t.Fatal("ARM driver unavailable to the IPSW picker")
}

func TestInstallSupervisorSingleInstanceAcrossPollsAndStopCancels(t *testing.T) {
	pid := os.Getpid()
	started := make(chan struct{}, 4)
	canceled := make(chan error, 4)

	drv := &fakeInstallSupervisorDriver{
		id:        driver.BuiltinStambhaDriverID,
		needsCont: true,
		vms: []driver.VMInfo{{
			Name:         "zero1",
			DriverID:     driver.BuiltinStambhaDriverID,
			Directory:    t.TempDir(),
			State:        "running",
			PID:          &pid,
			Capabilities: []string{driver.CapHosted},
		}},
		superviseFn: func(ctx context.Context, _ string, _ driver.SuperviseOptions) error {
			started <- struct{}{}
			<-ctx.Done()
			canceled <- ctx.Err()
			return ctx.Err()
		},
	}
	a, p := newFakeInstallSupervisorApp(t, drv)

	for range 10 {
		p.tick(t.Context())
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not start after poller ticks")
	}
	for range 5 {
		p.tick(t.Context())
	}
	if got := drv.superviseCalls.Load(); got != 1 {
		t.Fatalf("SuperviseInstall calls = %d, want 1", got)
	}
	waitSupervisorRegisteredCount(t, a, 1)

	if err := a.StopVM(driver.BuiltinStambhaDriverID, "zero1", false); err != nil {
		t.Fatalf("StopVM failed: %v", err)
	}
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("supervisor exit err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopVM did not cancel supervisor")
	}
	waitSupervisorRegisteredCount(t, a, 0)
}

func TestCanceledInstallCannotRestartVM(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinStambhaDriverID, Name: "canceled-install",
		State: "stopped", Directory: t.TempDir(),
	}
	drv := &fakeInstallSupervisorDriver{id: vm.DriverID, vms: []driver.VMInfo{vm}}
	a, _ := newFakeInstallSupervisorApp(t, drv)
	key := vm.Ref().Key()
	a.vm.installSupervisors[key] = rebootWatcherEntry{id: 1, cancel: func() {}}
	a.cancelInstallSupervisor(key)
	// A late callback may still have a live context after losing ownership.
	started, err := a.startWatchedVM(t.Context(), 1, vm.Ref(), true, false)
	if err != nil || started || drv.starts != 0 {
		t.Fatalf("late install restart: started=%v starts=%d err=%v", started, drv.starts, err)
	}
}

func TestInstallSupervisorLogsErrorsDeduplicatesUpdatesAndUnregisters(t *testing.T) {
	drv := &fakeInstallSupervisorDriver{
		id:        driver.BuiltinStambhaDriverID,
		needsCont: true,
		vms: []driver.VMInfo{{
			Name:         "zero-err",
			DriverID:     driver.BuiltinStambhaDriverID,
			Directory:    t.TempDir(),
			State:        "stopped",
			Capabilities: []string{driver.CapHosted},
		}},
		superviseFn: func(_ context.Context, _ string, opts driver.SuperviseOptions) error {
			if opts.OnUpdate != nil {
				upd := driver.InstallUpdate{
					Progress: driver.InstallProgress{
						Stage:   driver.InstallStageRestoring,
						Step:    "format_media",
						Percent: 23,
						Summary: plugin.LocalizedText{EnUS: "Partitioning and formatting the virtual system disk"},
					},
				}
				opts.OnUpdate(upd)
				opts.OnUpdate(upd)
			}
			return errors.New("apple restore error 53")
		},
	}
	a, _ := newFakeInstallSupervisorApp(t, drv)

	if err := a.StartVM(driver.BuiltinStambhaDriverID, "zero-err"); err != nil {
		t.Fatalf("StartVM failed: %v", err)
	}
	waitSupervisorRegisteredCount(t, a, 0)

	a.mu.Lock()
	logs := append([]string(nil), a.obs.recentLogs...)
	a.mu.Unlock()

	errLines := 0
	milestoneLines := 0
	for _, line := range logs {
		if strings.Contains(line, "Install error: apple restore error 53") {
			errLines++
		}
		if strings.Contains(line, "Partitioning and formatting the virtual system disk") {
			milestoneLines++
		}
	}
	if errLines != 1 {
		t.Fatalf("install error lines = %d, want 1; logs=%v", errLines, logs)
	}
	if milestoneLines != 1 {
		t.Fatalf("milestone lines = %d, want 1 (deduplicated); logs=%v", milestoneLines, logs)
	}
}

func TestInstallSupervisorStartNextCallsStartVM(t *testing.T) {
	done := make(chan error, 1)
	var drv *fakeInstallSupervisorDriver
	drv = &fakeInstallSupervisorDriver{
		id:        driver.BuiltinStambhaDriverID,
		needsCont: true,
		vms: []driver.VMInfo{{
			Name:         "zero-next",
			DriverID:     driver.BuiltinStambhaDriverID,
			Directory:    t.TempDir(),
			State:        "stopped",
			Capabilities: []string{driver.CapHosted},
		}},
		superviseFn: func(ctx context.Context, _ string, opts driver.SuperviseOptions) error {
			drv.mu.Lock()
			drv.vms[0].State = "stopped"
			drv.vms[0].PID = nil
			drv.mu.Unlock()
			err := opts.StartNext(ctx)
			drv.mu.Lock()
			drv.needsCont = false
			drv.mu.Unlock()
			done <- err
			return err
		},
	}
	a, _ := newFakeInstallSupervisorApp(t, drv)

	if err := a.StartVM(driver.BuiltinStambhaDriverID, "zero-next"); err != nil {
		t.Fatalf("initial StartVM failed: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StartNext failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StartNext did not complete")
	}
	waitSupervisorRegisteredCount(t, a, 0)

	drv.mu.Lock()
	starts := drv.starts
	drv.mu.Unlock()
	if starts != 2 {
		t.Fatalf("driver Start calls = %d, want 2 (initial StartVM + StartNext)", starts)
	}
	if got := drv.superviseCalls.Load(); got != 1 {
		t.Fatalf("SuperviseInstall calls = %d, want 1 (StartNext must not spawn duplicate supervisor)", got)
	}
}

func TestInstallSupervisorAlreadySupervisedLogsOnceAndRetriesAfterCooldown(t *testing.T) {
	baseNow := time.Date(2026, 12, 8, 5, 50, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := baseNow
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		curNow = next
		clockMu.Unlock()
	}

	pid := os.Getpid()
	called := make(chan struct{}, 16)
	drv := &fakeInstallSupervisorDriver{
		id:        driver.BuiltinStambhaDriverID,
		needsCont: true,
		vms: []driver.VMInfo{{
			Name:         "zero-shared",
			DriverID:     driver.BuiltinStambhaDriverID,
			Directory:    t.TempDir(),
			State:        "running",
			PID:          &pid,
			Capabilities: []string{driver.CapHosted},
		}},
		superviseFn: func(context.Context, string, driver.SuperviseOptions) error {
			called <- struct{}{}
			return driver.ErrAlreadySupervised
		},
	}
	a, p := newFakeInstallSupervisorApp(t, drv)
	a.vm.installClock = now

	p.tick(t.Context())
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not run on first poll tick")
	}
	waitSupervisorRegisteredCount(t, a, 0)

	for i := 1; i < 10; i++ {
		setNow(baseNow.Add(time.Duration(i) * 30 * time.Second))
		p.tick(t.Context())
	}
	if got := drv.superviseCalls.Load(); got != 1 {
		t.Fatalf("SuperviseInstall calls across 10 poll ticks = %d, want 1", got)
	}

	countAlreadySupervisedLogs := func() ([]string, int) {
		a.mu.Lock()
		logs := append([]string(nil), a.obs.recentLogs...)
		a.mu.Unlock()
		n := 0
		for _, line := range logs {
			if strings.Contains(line, "Install supervisor already running in another process for zero-shared") {
				n++
			}
		}
		return logs, n
	}
	if logs, count := countAlreadySupervisedLogs(); count != 1 {
		t.Fatalf("already-supervised log lines across 10 poll ticks = %d, want 1; logs=%v", count, logs)
	}

	setNow(baseNow.Add(installSupervisedElsewhereFor + time.Second))
	p.tick(t.Context())
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not retry after installSupervisedElsewhereFor")
	}
	waitSupervisorRegisteredCount(t, a, 0)

	if got := drv.superviseCalls.Load(); got != 2 {
		t.Fatalf("SuperviseInstall calls after cooldown = %d, want 2", got)
	}
	if logs, count := countAlreadySupervisedLogs(); count != 2 {
		t.Fatalf("already-supervised log lines after retry = %d, want 2; logs=%v", count, logs)
	}
}

func TestInstallFailureBacksOffAndLogsCause(t *testing.T) {
	pid := os.Getpid()
	vm := driver.VMInfo{Name: "failed", DriverID: driver.BuiltinStambhaDriverID, Directory: t.TempDir(), State: "running", PID: &pid, Capabilities: []string{driver.CapHosted}}
	drv := &fakeInstallSupervisorDriver{id: vm.DriverID, needsCont: true, vms: []driver.VMInfo{vm}, superviseFn: func(context.Context, string, driver.SuperviseOptions) error {
		return errors.New("bad Preboot checksum")
	}}
	a, _ := newFakeInstallSupervisorApp(t, drv)
	for range 5 {
		a.ensureInstallSupervisorWithMode(vm, false)
		waitSupervisorRegisteredCount(t, a, 0)
	}
	if calls := drv.superviseCalls.Load(); calls != 1 {
		t.Errorf("immediate retries: %d calls", calls)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if count := strings.Count(strings.Join(a.obs.recentLogs, "\n"), "bad Preboot checksum"); count != 1 {
		t.Fatalf("expected one visible diagnostic, got %d", count)
	}
}
