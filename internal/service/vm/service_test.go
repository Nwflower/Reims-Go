package vm

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestSuspendProbeRefreshesInventory(t *testing.T) {
	vm := driver.VMListItem{DriverID: driver.BuiltinReimsMacOSDriverID, State: "running"}
	var before, after strings.Builder
	AppendPollSignature(&before, "vm", "", vm)
	if CanSuspendMacOS([]driver.VMListItem{vm}) {
		t.Fatal("implicit support")
	}
	vm.Capabilities = []string{driver.CapSuspend}
	AppendPollSignature(&after, "vm", "", vm)
	if before.String() == after.String() || !CanSuspendMacOS([]driver.VMListItem{vm}) {
		t.Fatal("probe result cannot reach UI")
	}
}

func TestShutdownWaitsOnlyInterruptsMatchingDriver(t *testing.T) {
	var waits ShutdownWaits
	x86 := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "mac")
	arm := driver.NewVMRef(driver.BuiltinFyRunArm64DriverID, "mac")
	err := waits.Run(t.Context(), arm, false, func(armCtx context.Context) error {
		err := waits.Run(t.Context(), x86, false, func(x86Ctx context.Context) error {
			waits.Interrupt(x86)
			if armCtx.Err() != nil || !errors.Is(context.Cause(x86Ctx), driver.ErrStopSuperseded) {
				t.Fatal("interrupted wrong shutdown")
			}
			// A simultaneous clean exit must not let a restart proceed.
			return nil
		})
		if !errors.Is(err, driver.ErrStopSuperseded) || StopResult(err) != nil {
			t.Fatalf("invalid shutdown result %v", err)
		}
		return armCtx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCloseTargetSeparatesSameNamedGuests(t *testing.T) {
	x86, arm := 123, 456
	rows := []driver.VMListItem{{DriverID: driver.BuiltinFyRunArm64DriverID, Name: "mac", State: "running", PID: &arm}, {Name: "mac", State: "running", PID: &x86}}
	for key, want := range map[string]int{"mac": x86, driver.BuiltinReimsMacOSDriverID + ":mac": x86, driver.BuiltinFyRunArm64DriverID + ":mac": arm, "other:mac": 0} {
		if _, pid := CloseTarget(rows, key); pid != want {
			t.Errorf("%s matched %d", key, pid)
		}
	}
	rows[0].Headless = true
	if _, pid := CloseTarget(rows, driver.BuiltinFyRunArm64DriverID+":mac"); pid != 0 {
		t.Fatal("headless guest matched")
	}
}

type stubDriver struct {
	id         string
	validate   []driver.ValidationIssue
	createdReq *driver.CreateRequest
	started    bool
}

func (d *stubDriver) ID() string                                    { return d.id }
func (d *stubDriver) DisplayName() plugin.LocalizedText             { return plugin.LocalizedText{EnUS: d.id} }
func (d *stubDriver) RuntimeKind() string                           { return "" }
func (d *stubDriver) RuntimeAPIRange() string                       { return "" }
func (d *stubDriver) Capabilities() []string                        { return nil }
func (d *stubDriver) List(context.Context) ([]driver.VMInfo, error) { return nil, nil }
func (d *stubDriver) Show(context.Context, string) (driver.VMInfo, error) {
	return driver.VMInfo{}, errors.New("not found")
}
func (d *stubDriver) CreateSchema() *plugin.SettingsSchema   { return nil }
func (d *stubDriver) SettingsSchema() *plugin.SettingsSchema { return nil }
func (d *stubDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return d.validate
}
func (d *stubDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (d *stubDriver) Create(_ context.Context, req driver.CreateRequest, _, _ io.Writer) error {
	cp := req
	d.createdReq = &cp
	return nil
}
func (d *stubDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error { return nil }
func (d *stubDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	d.started = true
	return driver.StartResult{}, nil
}
func (d *stubDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error   { return nil }
func (d *stubDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error { return nil }

func TestCreateWithDriverAppliesHookPatchesWithoutOverridingExplicit(t *testing.T) {
	drv := &stubDriver{id: "test.driver"}
	reg := plugin.NewRegistry(nil)
	var (
		mu            sync.Mutex
		afterObserved string
		afterDone     = make(chan struct{}, 1)
	)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.driver.plugin", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.id, drv)
			reg.Hooks().Subscribe(sc, plugin.HookRegistration{
				Event:   plugin.EventVMBeforeCreate,
				Builtin: true,
				Handler: func(_ context.Context, _ any) (any, error) {
					return plugin.BeforeCreateResult{
						Patches: map[string]any{"cpus": 4, "memory": "8G"},
					}, nil
				},
			})
			reg.Hooks().Subscribe(sc, plugin.HookRegistration{
				Event:   plugin.EventVMAfterCreate,
				Builtin: true,
				Handler: func(_ context.Context, payload any) (any, error) {
					ev, _ := payload.(plugin.VMEventPayload)
					mu.Lock()
					afterObserved = ev.DriverID + ":" + ev.VMName
					mu.Unlock()
					select {
					case afterDone <- struct{}{}:
					default:
					}
					return nil, nil
				},
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)

	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "demo",
		Options:  map[string]any{"cpus": 8},
	}
	gotDrv, err := CreateWithDriver(context.Background(), reg, router, nil, req, CreateOptions{})
	if err != nil {
		t.Fatalf("CreateWithDriver failed: %v", err)
	}
	if gotDrv != drv || drv.createdReq == nil {
		t.Fatal("expected driver Create to be invoked")
	}
	if drv.createdReq.Options["cpus"] != 8 {
		t.Fatalf("explicit cpus should not be overridden, got %v", drv.createdReq.Options["cpus"])
	}
	if drv.createdReq.Options["memory"] != "8G" {
		t.Fatalf("expected hook patch memory=8G, got %v", drv.createdReq.Options["memory"])
	}
	select {
	case <-afterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventVMAfterCreate")
	}
	mu.Lock()
	gotAfter := afterObserved
	mu.Unlock()
	if gotAfter != "test.driver:demo" {
		t.Fatalf("expected afterCreate observation, got %q", gotAfter)
	}
}

func TestValidateSnapshotName(t *testing.T) {
	if got, err := ValidateSnapshotName(i18n.EnUS, "  clean-snap  "); err != nil || got != "clean-snap" {
		t.Fatalf("ValidateSnapshotName valid = (%q, %v)", got, err)
	}
	if _, err := ValidateSnapshotName(i18n.EnUS, "   "); err == nil {
		t.Fatal("expected error for empty snapshot name")
	}
	if _, err := ValidateSnapshotName(i18n.EnUS, string(make([]rune, 65))); err == nil {
		t.Fatal("expected error for too-long snapshot name")
	}
}

func TestColdRebootQMPAddrs(t *testing.T) {
	res := driver.StartResult{
		PostStart: []plugin.PostStartAction{
			{Kind: "other", Params: map[string]any{"qmp_addr": "ignored"}},
			{Kind: "qmp.watch_cold_reboot", Params: map[string]any{"qmp_addr": "127.0.0.1:4444"}},
		},
	}
	addrs := ColdRebootQMPAddrs(res)
	if len(addrs) != 1 || addrs[0] != "127.0.0.1:4444" {
		t.Fatalf("ColdRebootQMPAddrs = %v, want [127.0.0.1:4444]", addrs)
	}
}
