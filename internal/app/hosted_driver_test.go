package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/testutil/fakedriver"
)

// TestHelperFakeDriver and TestHelperFakeVM turn the test binary into the fake
// Sidecar driver and the VM process it spawns.
func TestHelperFakeDriver(t *testing.T) { fakedriver.MaybeServe() }
func TestHelperFakeVM(t *testing.T)     { fakedriver.MaybeRunVM() }

type twoDriverApp struct {
	app                   *App
	hosted, process       driver.Driver
	hostedRef, processRef driver.VMRef
	harness               *fakedriver.Harness
	svc                   *lifecycle.Service
	hostedDir, processDir string
}

func newTwoDriverApp(t *testing.T) *twoDriverApp {
	t.Helper()
	h := fakedriver.NewHarness(t)
	hosted := h.Add("hosted", "test.fake.hosted", "test.driver.hosted")
	process := h.Add("process", "test.fake.process", "test.driver.process")
	ctx := context.Background()
	for _, d := range []driver.Driver{hosted, process} {
		if err := d.Create(ctx, driver.CreateRequest{DriverID: d.ID(), Name: "dev"}, io.Discard, io.Discard); err != nil {
			t.Fatalf("create on %s: %v", d.ID(), err)
		}
	}
	svc := lifecycle.New(h.Registry, h.Router, nil)
	a := &App{
		cfg:          &config.Config{DataRoot: h.DataRoot},
		pollWake:     make(chan struct{}, 1),
		driverRouter: h.Router,
		vmStateTable: h.States,
		lifecycleSvc: svc,
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
			diskPaths:      map[string]cachedDiskPath{},
			procSamples:    map[string]host.ProcessSample{},
		},
	}
	t.Cleanup(func() {
		a.releaseVMThumbnailForDriver(hosted.ID(), "dev")
		a.releaseVMThumbnailForDriver(process.ID(), "dev")
	})
	tw := &twoDriverApp{
		app: a, hosted: hosted, process: process, harness: h, svc: svc,
		hostedRef: driver.NewVMRef(hosted.ID(), "dev"), processRef: driver.NewVMRef(process.ID(), "dev"),
	}
	_, hv, err := h.Router.ResolveRef(ctx, tw.hostedRef)
	if err != nil {
		t.Fatal(err)
	}
	_, pv, err := h.Router.ResolveRef(ctx, tw.processRef)
	if err != nil {
		t.Fatal(err)
	}
	tw.hostedDir, tw.processDir = hv.Directory, pv.Directory
	if tw.hostedDir == "" || tw.hostedDir == tw.processDir {
		t.Fatalf("VM directories must differ per driver: %q vs %q", tw.hostedDir, tw.processDir)
	}
	return tw
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (tw *twoDriverApp) listed(t *testing.T, ref driver.VMRef) driver.VMListItem {
	t.Helper()
	vms, err := tw.app.listVMsInternal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, vm := range vms {
		if vm.Name == ref.Name && driver.CanonicalDriverID(vm.DriverID) == ref.DriverID {
			return vm
		}
	}
	t.Fatalf("%v is not listed", ref)
	return driver.VMListItem{}
}

func TestHostedStateReachesTheVMList(t *testing.T) {
	tw := newTwoDriverApp(t)
	ctx := context.Background()
	if _, err := tw.svc.Start(ctx, tw.hostedRef, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hosted VM to report ready", func() bool {
		vm := tw.listed(t, tw.hostedRef)
		return vm.State == "running" && vm.Ready != nil && *vm.Ready
	})
	vm := tw.listed(t, tw.hostedRef)
	if vm.PID != nil || !driver.IsHosted(vm.Capabilities) {
		t.Fatalf("hosted VM = %+v, want no PID and the hosted capability", vm)
	}
	if vm.GuestOS == nil || vm.GuestOS.Family != driver.GuestFamilyLinux {
		t.Fatalf("GuestOS = %+v, want family linux", vm.GuestOS)
	}
	if len(vm.Endpoints) != 1 || vm.Endpoints[0].Kind != driver.EndpointWSL || !vm.Endpoints[0].Ready {
		t.Fatalf("Endpoints = %+v, want one ready wsl endpoint", vm.Endpoints)
	}
	if other := tw.listed(t, tw.processRef); other.State != "stopped" {
		t.Fatalf("starting the hosted VM moved the same-name process VM to %q", other.State)
	}

	// Without a pushed report the host still lists the VM from the driver.
	tw.harness.States.Delete(tw.hostedRef)
	if vm := tw.listed(t, tw.hostedRef); vm.State != "running" {
		t.Fatalf("hosted VM without a pushed report = %q, want running from driver/show", vm.State)
	}
}

func TestSameNameVMsOfTwoDriversStayIsolatedInTheApp(t *testing.T) {
	tw := newTwoDriverApp(t)
	a := tw.app

	if err := a.SetVMNote(tw.hosted.ID(), "dev", "hosted note"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetVMNote(tw.process.ID(), "dev", "process note"); err != nil {
		t.Fatal(err)
	}
	if got := a.GetVMNote(tw.hosted.ID(), "dev"); got != "hosted note" {
		t.Fatalf("hosted note = %q", got)
	}
	if got := a.GetVMNote(tw.process.ID(), "dev"); got != "process note" {
		t.Fatalf("process note = %q", got)
	}
	for dir, want := range map[string]string{tw.hostedDir: "hosted note", tw.processDir: "process note"} {
		raw, err := os.ReadFile(filepath.Join(dir, vmNoteFileName))
		if err != nil || strings.TrimSpace(string(raw)) != want {
			t.Fatalf("note file in %s = %q, %v; want %q", dir, raw, err, want)
		}
	}
	if err := a.SetVMNote(tw.hosted.ID(), "dev", ""); err != nil {
		t.Fatal(err)
	}
	if a.GetVMNote(tw.hosted.ID(), "dev") != "" || a.GetVMNote(tw.process.ID(), "dev") != "process note" {
		t.Fatal("clearing one VM's note touched the other")
	}

	if logs, err := a.ReadVMLogs(tw.hosted.ID(), "dev", false); err != nil || logs == "" {
		t.Fatalf("ReadVMLogs = %q, %v", logs, err)
	}
	if _, err := a.GetVMInfo("", "dev"); err == nil {
		t.Fatal("a bare same-name lookup was not rejected as ambiguous")
	}
}

func TestHostedVMIsGatedFromWindowAndProcessFeatures(t *testing.T) {
	tw := newTwoDriverApp(t)
	a := tw.app
	ctx := context.Background()
	id := tw.hosted.ID()

	// Not running and not ready: nothing to open.
	if err := a.FocusVMWindow(id, "dev"); err == nil || !strings.Contains(err.Error(), "no ready endpoint") {
		t.Fatalf("FocusVMWindow on a stopped hosted VM = %v", err)
	}

	if _, err := tw.svc.Start(ctx, tw.hostedRef, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hosted VM to run", func() bool { return tw.listed(t, tw.hostedRef).State == "running" })
	if cmd, err := a.GetVMEndpointCommand(id, "dev", driver.EndpointWSL); err != nil || cmd != "wsl.exe -d dev" {
		t.Fatalf("endpoint command = %q, %v", cmd, err)
	}
	if _, err := a.GetVMEndpointCommand(tw.process.ID(), "dev", driver.EndpointWSL); err == nil {
		t.Fatal("the stopped same-name process VM exposed the hosted VM's endpoint")
	}
	stats, err := a.GetVMStats(id, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Running || stats.PID != 0 || stats.WindowFullscreen || stats.CPUPercent != 0 || stats.MemoryRSSBytes != 0 {
		t.Fatalf("hosted stats = %+v, want running with no process telemetry", stats)
	}

	_, err = a.ToggleVMFullscreen(id, "dev")
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_VM_WINDOW_NOT_FOUND" {
		t.Fatalf("ToggleVMFullscreen = %v, want E_VM_WINDOW_NOT_FOUND", err)
	}
	if err := a.CopyVMScreenshot(id, "dev"); err == nil {
		t.Fatal("a hosted VM must not offer screenshots")
	}
	if _, err := a.SetVMAffinity(id, "dev", VMAffinityUpdate{}); err == nil {
		t.Fatal("a hosted VM must not accept CPU affinity")
	}
	if _, err := a.TypeText(id, "dev", "hello"); err == nil {
		t.Fatal("a hosted VM must not accept QMP typing")
	}
	if thumb, err := a.GetVMThumbnail(id, "dev"); err != nil || thumb.Live {
		t.Fatalf("GetVMThumbnail = %+v, %v; want no live frame", thumb, err)
	}
}

func TestProcessVMStatsFollowTheSpawnedJob(t *testing.T) {
	tw := newTwoDriverApp(t)
	a := tw.app
	ctx := context.Background()
	if _, err := tw.svc.Start(ctx, tw.processRef, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	// End the VM process before the test binary exits: Windows cannot delete
	// the test executable while a child of it still runs.
	t.Cleanup(func() {
		_ = tw.svc.Stop(ctx, tw.processRef, true, io.Discard, io.Discard)
		waitFor(t, "the process VM's job to end", func() bool {
			return !tw.harness.Broker.IsManagedVMRunning(tw.process.ID(), "dev")
		})
	})
	waitFor(t, "the broker to track the spawned VM", func() bool {
		return tw.harness.Broker.IsManagedVMRunning(tw.process.ID(), "dev")
	})
	stats, err := a.GetVMStats(tw.process.ID(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Running || stats.PID <= 0 {
		t.Fatalf("process VM stats = %+v, want running with a PID", stats)
	}
	if hostedStats, err := a.GetVMStats(tw.hosted.ID(), "dev"); err != nil || hostedStats.Running || hostedStats.PID != 0 {
		t.Fatalf("same-name hosted VM stats = %+v, %v; want stopped", hostedStats, err)
	}
}
