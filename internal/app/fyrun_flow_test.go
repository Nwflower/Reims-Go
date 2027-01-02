package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Nwflower/reims-go/pkg/drivertest/graphics"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/app/diagnostics"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestFyRunOnlyMacOSRuntime(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "unavailable-legacy"}
	d := macosdriver.NewReimsMacOSDriver(func() config.Config { return cfg }, macosdriver.Options{})
	a := newDisplayTestApp(t, d)
	a.cfg = &cfg
	m := rt.Manifest{Kind: rt.FyRunKind, Commit: "abc1234", RuntimeAPI: rt.FyRunRuntimeAPI, Platform: rt.HostRuntimePlatform(), Capabilities: []string{rt.FyRunMacOSCapability}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cfg.RuntimesDir(), rt.FyRunKind, m.Commit)
	for file, body := range map[string]string{"manifest.json": string(data), "bin/fyrun.exe": "control", "bin/reims_vgpu_c.dll": "gpu", "share/ReimsGraphics.rom": "rom"} {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	graphics.Write(t, dir, "v1")
	payload, err := a.startHookPayload(t.Context(), d, driver.VMInfo{Name: "mac"}, plugin.BeforeStartPayload{})
	if err != nil || payload.RuntimeKind != rt.FyRunKind || !slices.Contains(payload.RuntimeCaps, rt.FyRunMacOSCapability) {
		t.Fatalf("hook = %+v, err = %v", payload, err)
	}
	if path := a.activeQemuPath(); path != filepath.Join(dir, "bin", "fyrun.exe") {
		t.Fatalf("guest peer = %q", path)
	}
	check := func(ready bool) {
		t.Helper()
		plan, err := a.getCreatePlan(CreatePlanRequest{}, createPlanDeps{})
		if err != nil || plan.DiskController != "nvme" || plan.HostReady == nil || *plan.HostReady != ready || !ready && plan.HostReadinessReason == "" {
			t.Fatalf("plan = %+v, err = %v", plan, err)
		}
	}
	check(true)
	store := registry.Store{Dir: registry.Dir(cfg.DataRoot)}
	vmDir := t.TempDir()
	if err := store.RegisterVM(t.Context(), "mac", vmDir); err != nil {
		t.Fatal(err)
	}
	h := a.hostAPISvc()
	if _, _, err := h.fyRunMigration(vmDir, false); err == nil {
		t.Fatal("migration accepted a directory in place of a registered name")
	}
	migrator, got, err := h.fyRunMigration("mac", false)
	img, hasImg := migrator.Img.(fyrun.ImgClient)
	_, hasESP := migrator.OpenCore.(opencore.ESPAssembler)
	if err != nil || got != vmDir || !hasImg || img.Exe != a.activeQemuPath() || !hasESP || migrator.ResolveUpgradeOpts == nil {
		t.Fatalf("migration setup = %+v, dir = %s, err = %v", migrator, got, err)
	}
	if err := os.Remove(filepath.Join(dir, "share", "ReimsGraphics.rom")); err != nil {
		t.Fatal(err)
	}
	check(false)
	if a.activeQemuPath() != "" || cfg.ActiveRuntime != "unavailable-legacy" {
		t.Fatal("incomplete runtime accepted or legacy preference changed")
	}
	if _, got, err := h.fyRunMigration("mac", true); err != nil || got != vmDir {
		t.Fatalf("rollback blocked without ROM: %v", err)
	}
}

func TestDesktopFyRunConsoleDispatch(t *testing.T) {
	dir := t.TempDir()
	ep := fyrun.ControlEndpoint(dir)
	created, _ := host.ProcessCreateTime(uint32(os.Getpid()))
	data, err := json.Marshal(fyrun.RuntimeState{PID: os.Getpid(), CreatedAt: created, Endpoint: ep})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if endpoint, ok := resolveFyRunConsole(t.Context(), dir); !ok || endpoint != ep {
		t.Fatalf("endpoint = %q, ok = %v", endpoint, ok)
	}
	if !macOSBusy(dir) || !vmLogFiles(driver.VMInfo{Directory: dir, DriverID: guest.IDDriver}).FyRun {
		t.Fatal("live FyRun state ignored during migration or log selection")
	}
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	if got := runningPIDByName([]driver.VMListItem{{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "mac", Dir: dir}}, "mac"); got != os.Getpid() {
		t.Fatalf("live PID = %d", got)
	}
	for _, m := range []*console.Manager{
		newComputerUseService(func(context.Context, string) string { return "fyrun://" + ep }).(*console.Manager),
		a.hostAPISvc().fallbackComputerUseMgr(a),
	} {
		t.Cleanup(m.Close)
		// Exercise the concrete client's HID conversion before any wire I/O.
		// QMP would attempt a greeting on a nonexistent socket.
		err := m.WithSession(t.Context(), dir, func(s *console.Session) error {
			return s.Execute("input-send-event", json.RawMessage(`{"events":[{"type":"key","data":{"down":true,"key":{"type":"qcode","data":"bad-usb-key"}}}]}`))
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported USB keyboard key") {
			t.Fatalf("FyRun dispatch = %v", err)
		}
	}
}

func TestFyRunLogPairAndExport(t *testing.T) {
	vm := driver.VMInfo{Name: "mac", Directory: t.TempDir(), DriverID: driver.BuiltinReimsMacOSDriverID, State: "stopped"}
	dir := filepath.Join(vm.Directory, "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i, file := range []string{"qemu.log", "serial.log", "fyrun.log", "fyrun-serial.log"} {
		path := filepath.Join(dir, file)
		if err := os.WriteFile(path, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1000+int64(i), 0)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	logs := vmLogFiles(vm)
	d, _ := logs.Read(vm.Directory, false)
	s, _ := logs.Read(vm.Directory, true)
	if !logs.FyRun || d != "fyrun.log" || s != "fyrun-serial.log" {
		t.Fatalf("wrong pair %q %q", d, s)
	}
	res, err := diagnostics.WriteZip(t.TempDir(), "mac", time.Now(), diagnostics.Bundle{VMInfo: &vm, FyRun: logs.FyRun, QEMULog: d, SerialLog: s})
	if err != nil || !slices.Contains(res.IncludedFiles, d) || !slices.Contains(res.IncludedFiles, s) {
		t.Fatalf("zip files = %v, err = %v", res.IncludedFiles, err)
	}
	vm.State = "running"
	if vmLogFiles(vm).FyRun {
		t.Fatal("stale log overrode live QEMU")
	}

	// Migrated FyRun VM paused/crashed without qemu.log must still pick fyrun logs.
	noQemu := driver.VMInfo{Name: "mac-fy", Directory: t.TempDir(), DriverID: driver.BuiltinReimsMacOSDriverID, State: "paused"}
	noQemuLogs := filepath.Join(noQemu.Directory, "logs")
	if err := os.Mkdir(noQemuLogs, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"fyrun.log", "fyrun-serial.log"} {
		if err := os.WriteFile(filepath.Join(noQemuLogs, file), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, st := range []string{"paused", "running"} {
		noQemu.State = st
		got := vmLogFiles(noQemu)
		if !got.FyRun || got.Driver != "fyrun.log" || got.Serial != "fyrun-serial.log" {
			t.Fatalf("state=%s without qemu.log picked %+v, want FyRun logs", st, got)
		}
	}
}

func TestMacOSDriverOrNewFallback(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	cfg := config.Config{DataRoot: t.TempDir()}
	drv := macosdriver.OrNew(nil, func() config.Config { return cfg })
	if drv == nil || drv.RuntimeKind() != rt.FyRunKind {
		t.Fatalf("OrNew(nil) = %v, want FyRun macOS driver", drv)
	}
}

func TestFyRunMigrationCommandValidation(t *testing.T) {
	a := &App{}
	for i, args := range []map[string]any{{"name": "vm", "discard_legacy_suspend": "true"}, {"name": "vm", "dir": "external"}, {"name": 33}} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if _, handled, err := a.fyRunCommand(guest.ID, "fyrun.migrate", args); !handled || err == nil {
				t.Fatalf("handled=%v err=%v", handled, err)
			}
		})
	}
	if _, handled, _ := a.fyRunCommand("third.party", "fyrun.migrate", nil); handled {
		t.Fatal("claimed another plugin command")
	}
}

func TestFyRunOnlyNetworkAndDeviceSettings(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	cfg := config.Config{DataRoot: t.TempDir()}
	d := macosdriver.NewReimsMacOSDriver(func() config.Config { return cfg }, macosdriver.Options{})
	a := newDisplayTestApp(t, d)
	a.cfg = &cfg

	store := registry.Store{Dir: registry.Dir(cfg.DataRoot)}
	vmDir := filepath.Join(cfg.DataRoot, "vms", "mac-net")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	vmConfig := registry.VMConfig{
		"name":       "mac-net",
		"profile":    "q35-x86_64",
		"cpus":       int64(4),
		"memory_mib": int64(8192),
		"disk":       "disk.raw",
		"q35": map[string]any{
			"disk_controller": "nvme",
			"opencore":        "opencore.img",
			"firmware_code":   "OVMF_CODE.fd",
			"firmware_vars":   "OVMF_VARS.fd",
		},
		"network": map[string]any{
			"enabled":  true,
			"mac":      "52:54:00:12:34:56",
			"ssh_port": int64(2222),
		},
	}
	if err := store.CreateVMConfig(t.Context(), vmDir, vmConfig); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterVM(t.Context(), "mac-net", vmDir); err != nil {
		t.Fatal(err)
	}

	// No legacy reims-vgpu runtime is installed; network settings must succeed via FyRun driver,
	// including when driverRouter is temporarily nil (e.g. during startup or plugin reload).
	got, err := a.GetVMNetworkSettings("mac-net")
	if err != nil {
		t.Fatalf("GetVMNetworkSettings without legacy runtime failed: %v", err)
	}
	if got.Mode != "nat" || !got.Ready || got.Running {
		t.Fatalf("initial network settings = %+v, want nat/ready/stopped", got)
	}
	noRouterApp := &App{cfg: &cfg}
	if gotNoRouter, err := noRouterApp.GetVMNetworkSettings("mac-net"); err != nil || gotNoRouter.Mode != "nat" {
		t.Fatalf("GetVMNetworkSettings with nil driverRouter = (%+v, %v), want nat/nil", gotNoRouter, err)
	}

	// Switch NAT -> off -> nat without requiring reims-ctl.
	offState, err := a.ApplyVMNetwork("mac-net", "off", "")
	if err != nil {
		t.Fatalf("ApplyVMNetwork(off) failed: %v", err)
	}
	if offState.Mode != "off" || !offState.Ready {
		t.Fatalf("after off = %+v, want off/ready", offState)
	}
	docAfterOff, err := registry.ReadVMConfig(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	if docAfterOff.Table("network")["enabled"] != false {
		t.Fatalf("vm.toml network.enabled = %v, want false", docAfterOff.Table("network")["enabled"])
	}
	if _, hasSSH := docAfterOff.Table("network")["ssh_port"]; hasSSH {
		t.Fatalf("vm.toml network.ssh_port should be cleared when switching off, got %v", docAfterOff.Table("network")["ssh_port"])
	}

	natState, err := a.ApplyVMNetwork("mac-net", "nat", "")
	if err != nil {
		t.Fatalf("ApplyVMNetwork(nat) failed: %v", err)
	}
	if natState.Mode != "nat" || !natState.Ready {
		t.Fatalf("after nat = %+v, want nat/ready", natState)
	}

	// Extra devices query must not fail with missing legacy runtime errors.
	if devs, err := a.GetVMExtraDevices("mac-net"); err != nil || len(devs) != 0 {
		t.Fatalf("GetVMExtraDevices = (%+v, %v), want empty/nil", devs, err)
	}
	// GetVMUSB routes through the FyRun runtime rather than legacy reims-ctl.
	if _, err := a.GetVMUSB("mac-net"); err == nil || strings.Contains(err.Error(), "reims-ctl") {
		t.Fatalf("GetVMUSB without installed FyRun runtime = %v, want FyRun runtime error", err)
	}
}

func TestFyRunGuestToolsAttachDetachRecordsPendingChangeWhenRunning(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	cfg := config.Config{DataRoot: t.TempDir()}
	d := macosdriver.NewReimsMacOSDriver(func() config.Config { return cfg }, macosdriver.Options{})
	a := newDisplayTestApp(t, d)
	a.cfg = &cfg
	a.ctx = t.Context()
	t.Cleanup(func() {
		if a.guestTools != nil {
			_ = a.guestTools.Close(context.Background())
		}
	})

	store := registry.Store{Dir: registry.Dir(cfg.DataRoot)}
	vmDir := filepath.Join(cfg.DataRoot, "vms", "mac-gt")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	vmConfig := registry.VMConfig{
		"name":       "mac-gt",
		"profile":    "q35-x86_64",
		"cpus":       int64(4),
		"memory_mib": int64(8192),
		"disk":       "disk.qcow2",
		"q35": map[string]any{
			"disk_controller": "nvme",
			"opencore":        "opencore.qcow2",
			"firmware_code":   "OVMF_CODE.fd",
			"firmware_vars":   "OVMF_VARS.fd",
		},
	}
	if err := store.CreateVMConfig(t.Context(), vmDir, vmConfig); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterVM(t.Context(), "mac-gt", vmDir); err != nil {
		t.Fatal(err)
	}
	created, _ := host.ProcessCreateTime(uint32(os.Getpid()))
	raw, err := json.Marshal(fyrun.RuntimeState{PID: os.Getpid(), CreatedAt: created, Endpoint: fyrun.ControlEndpoint(vmDir)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "fyrun.state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := a.AttachGuestTools("mac-gt"); err != nil {
		t.Fatalf("AttachGuestTools(running FyRun): %v", err)
	}
	gotAttach := a.vm.pendingChanges[vmKey("mac-gt")]
	if len(gotAttach) != 1 || gotAttach[0] != (PendingChange{Field: "guest_tools", From: "detached", To: "attached"}) {
		t.Fatalf("pending changes after attach = %+v, want guest_tools detached->attached", gotAttach)
	}

	if err := a.DetachGuestTools("mac-gt"); err != nil {
		t.Fatalf("DetachGuestTools(running FyRun): %v", err)
	}
	gotDetach := a.vm.pendingChanges[vmKey("mac-gt")]
	if len(gotDetach) != 1 || gotDetach[0] != (PendingChange{Field: "guest_tools", From: "detached", To: "ejected"}) && gotDetach[0] != (PendingChange{Field: "guest_tools", From: "attached", To: "ejected"}) {
		// appendPendingChanges merges consecutive changes on the same field (detached -> ejected) or records attached -> ejected.
		if len(gotDetach) == 0 || gotDetach[len(gotDetach)-1].Field != "guest_tools" || gotDetach[len(gotDetach)-1].To != "ejected" {
			t.Fatalf("pending changes after detach = %+v, want guest_tools -> ejected", gotDetach)
		}
	}
}

func TestStartHookPayloadReturnsCodedFyRunMissingError(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	cfg := config.Config{DataRoot: t.TempDir(), Locale: "en-US"}
	d := macosdriver.NewReimsMacOSDriver(func() config.Config { return cfg }, macosdriver.Options{})
	a := newDisplayTestApp(t, d)
	a.cfg = &cfg

	_, err := a.startHookPayload(t.Context(), d, driver.VMInfo{Name: "mac"}, plugin.BeforeStartPayload{})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_FYRUN_RUNTIME_MISSING" {
		t.Fatalf("startHookPayload without FyRun = %v, want CodedError E_FYRUN_RUNTIME_MISSING", err)
	}
	if !errors.Is(err, rt.ErrNoActiveRuntime) {
		t.Fatalf("startHookPayload err = %v, want wrapped rt.ErrNoActiveRuntime", err)
	}
}

func TestMacOSBusyAllowsStoppedNonFyRunDirectoryAndBlocksMalformedState(t *testing.T) {
	dir := t.TempDir()
	if macOSBusy(dir) {
		t.Fatal("macOSBusy returned true for a stopped legacy directory without fyrun.state.json")
	}
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !macOSBusy(dir) {
		t.Fatal("macOSBusy returned false for a directory with malformed fyrun.state.json")
	}
}

func TestRemoveSupersededLegacyRuntimeClearsMemorySelectionIncludingWire2(t *testing.T) {
	if !fyRunMacOSHost() {
		t.Skip("Windows x64 macOS runtime")
	}
	for _, tc := range []struct {
		name   string
		active string
	}{
		{name: "plain_commit", active: "old1234"},
		{name: "wire2_mode", active: "old1234-wire2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.Config{DataRoot: root, ActiveRuntime: tc.active}
			// Install ready FyRun so the legacy default runtime is removable.
			fyDir := filepath.Join(cfg.RuntimesDir(), rt.FyRunKind, "fyrun-v1.0.0")
			fyManifest, _ := json.Marshal(rt.Manifest{
				Kind: rt.FyRunKind, Commit: "fyrun-v1.0.0", RuntimeAPI: rt.FyRunRuntimeAPI,
				Platform: rt.HostRuntimePlatform(), Capabilities: []string{rt.FyRunMacOSCapability},
			})
			for rel, body := range map[string]string{
				"manifest.json": string(fyManifest), "bin/fyrun.exe": "ok",
				"bin/reims_vgpu_c.dll": "ok", "share/ReimsGraphics.rom": "ok",
			} {
				p := filepath.Join(fyDir, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			graphics.Write(t, fyDir, "v1")
			// Install legacy reims-vgpu runtime.
			legacyDir := filepath.Join(cfg.RuntimesDir(), "old1234")
			legacyManifest, _ := json.Marshal(rt.Manifest{
				Kind: rt.DefaultKind, Commit: "old1234", Platform: rt.HostRuntimePlatform(),
			})
			if err := os.MkdirAll(legacyDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(legacyDir, "manifest.json"), legacyManifest, 0o600); err != nil {
				t.Fatal(err)
			}

			a := &App{cfg: &cfg}
			if err := a.RemoveRuntime("old1234"); err != nil {
				t.Fatalf("RemoveRuntime(old1234): %v", err)
			}
			if a.cfg.ActiveRuntime != "" {
				t.Fatalf("in-memory ActiveRuntime = %q after removing %s, want empty", a.cfg.ActiveRuntime, tc.active)
			}
		})
	}
}

func TestArm64DiagnosticLogNames(t *testing.T) {
	logs := vmLogFiles(driver.VMInfo{Directory: t.TempDir(), DriverID: driver.BuiltinFyRunArm64DriverID})
	if !logs.FyRun || logs.Driver != "fyrun.log" || logs.Serial != "fyrun-serial.log" {
		t.Fatalf("wrong log names: %+v", logs)
	}
}
