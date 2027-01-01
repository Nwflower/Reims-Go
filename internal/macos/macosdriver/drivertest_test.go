package macosdriver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/pelletier/go-toml/v2"
)

// The driver talks to `reims-ctl` as a subprocess. These tests install a copy
// of the test binary as that executable; TestMain makes the copy answer
// `list --json` and `show <name>` from a fixture file.

const fakeCtlFixture = "fake-ctl.json"

type fakeCtlData struct {
	List []driver.VMListItem `json:"list"`
	Show map[string]string   `json:"show"`
}

func TestMain(m *testing.M) {
	if os.Getenv("REIMS_TEST_WIRELESS_HUB") == "1" {
		os.Exit(runFakeWirelessHub())
	}
	if os.Getenv("REIMS_TEST_QEMU_CHILD") == "1" {
		os.Exit(runIncomingQEMU())
	}
	if strings.HasPrefix(strings.ToLower(filepath.Base(os.Args[0])), "reims-ctl") {
		os.Exit(runFakeCtl(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func runFakeCtl(args []string) int {
	raw, err := os.ReadFile(filepath.Join(os.Getenv("XDG_DATA_HOME"), fakeCtlFixture))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake reims-ctl:", err)
		return 2
	}
	var data fakeCtlData
	if err := json.Unmarshal(raw, &data); err != nil {
		fmt.Fprintln(os.Stderr, "fake reims-ctl:", err)
		return 2
	}
	inspect := args[0] == "list" || args[0] == "show"
	if (os.Getenv("REIMS_CTL_INSPECT_ONLY") == "1") != inspect {
		fmt.Fprintln(os.Stderr, "unexpected inspect-only environment for", args)
		return 2
	}
	switch {
	case slices.Equal(args, []string{"start", "--help"}):
		if os.Getenv("NO_COLOR") != "1" {
			fmt.Fprintln(os.Stderr, "missing NO_COLOR")
			return 2
		}
		if os.Getenv("REIMS_TEST_CTL_SLOW_HELP") == "1" {
			time.Sleep(time.Minute)
		}
		if path := os.Getenv("REIMS_TEST_CHANGE_MEDIA_ON_HELP"); path != "" {
			if err := os.WriteFile(path, []byte("changed during probe"), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
		if os.Getenv("REIMS_TEST_CTL_FAIL_HELP") == "1" {
			fmt.Fprintln(os.Stderr, "fixture refused help")
			return 1
		}
		fmt.Println(os.Getenv("REIMS_TEST_CTL_START_HELP"))
		return 0
	case len(args) == 2 && args[0] == "list" && args[1] == "--json":
		out, _ := json.Marshal(data.List)
		fmt.Println(string(out))
		return 0
	case len(args) == 2 && args[0] == "show":
		if logPath := os.Getenv("REIMS_TEST_SHOW_LOG"); logPath != "" {
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = fmt.Fprintln(f, args[1])
				_ = f.Close()
			}
		}
		if text, ok := data.Show[args[1]]; ok {
			fmt.Print(text)
			if path := os.Getenv("REIMS_TEST_VM_CONFIG"); path != "" {
				raw, err := os.ReadFile(path)
				var cfg struct {
					Args []string `toml:"extra_args"`
				}
				if err != nil || toml.Unmarshal(raw, &cfg) != nil {
					return 2
				}
				fmt.Println("extra args  " + reims.JoinShellArgs(cfg.Args))
			}
			return 0
		}
		fmt.Fprintf(os.Stderr, "VM %q not found\n", args[1])
		return 1
	case (len(args) == 4 && args[0] == "set" && (args[2] == "--resolution" || args[2] == "--extra-args")) || (len(args) >= 2 && (args[0] == "start" || args[0] == "stop")):
		path := os.Getenv("REIMS_TEST_CTL_DISPLAY_LOG")
		if path != "" {
			command := strings.Join(args, " ")
			if args[0] == "start" {
				if path := os.Getenv("REIMS_TEST_CAPTURE_LEGACY"); path != "" {
					data, err := os.ReadFile(os.Getenv("REIMS_TEST_VM_CONFIG"))
					if err != nil || os.WriteFile(path, data, 0600) != nil {
						return 2
					}
				}
				if path := os.Getenv("REIMS_TEST_START_ARGV"); path != "" {
					raw, _ := json.Marshal(args)
					if err := os.WriteFile(path, raw, 0o600); err != nil {
						return 2
					}
				}
				command += " fixed=" + os.Getenv("REIMS_VGPU_WINDOW_FIXED_MODE")
				if aspect := os.Getenv("REIMS_VGPU_WINDOW_LOCK_ASPECT"); aspect != "" {
					command += " aspect=" + aspect
				}
			}
			log, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, err = fmt.Fprintln(log, command)
				if closeErr := log.Close(); err == nil {
					err = closeErr
				}
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			if args[0] == "set" && args[2] == "--resolution" && os.Getenv("REIMS_TEST_CTL_FAIL_RESOLUTION") == "1" {
				fmt.Fprintln(os.Stderr, "fixture refused resolution")
				return 1
			}
			if args[0] == "start" && os.Getenv("REIMS_TEST_CTL_FAIL_START") == "1" {
				fmt.Fprintln(os.Stderr, "fixture stopped at incoming launch")
				return 1
			}
			if args[0] == "start" && os.Getenv("REIMS_TEST_QMP_SCENARIO") != "" {
				return startIncomingQEMU(args)
			}
			return 0
		}
	}
	fmt.Fprintln(os.Stderr, "fake reims-ctl: unsupported arguments", args)
	return 2
}

// newFakeRuntimeDriver installs the fake reims-ctl as the active runtime and
// returns a driver using it, with three VMs: a normal one, one with an
// installer attached and one scheduled for recovery.
func newFakeRuntimeDriver(t *testing.T) *ReimsMacOSDriver {
	t.Helper()
	root := t.TempDir()
	cfg := config.Config{DataRoot: root, ActiveRuntime: "test-rt"}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	rtDir := filepath.Join(cfg.RuntimesDir(), "test-rt")
	manifest, _ := json.Marshal(rt.Manifest{SchemaVersion: 2, Commit: "test-rt", Kind: rt.DefaultKind, RuntimeAPI: "1.0.0"})
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, "manifest.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	ctlPath := rt.Installed{Dir: rtDir}.ControlPath()
	if err := os.MkdirAll(filepath.Dir(ctlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctlPath, exe, 0o755); err != nil {
		t.Fatal(err)
	}

	vmsDir := filepath.Join(root, "vms")
	dirs := map[string]string{}
	for _, name := range []string{"normal-vm", "installer-vm", "recovery-vm"} {
		dirs[name] = filepath.Join(vmsDir, name)
		if err := os.MkdirAll(dirs[name], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	startprep.WriteRecoveryMarker(dirs["recovery-vm"], "on")
	pid := 4242
	data := fakeCtlData{
		List: []driver.VMListItem{
			{Name: "normal-vm", Dir: dirs["normal-vm"], PID: &pid, State: "running"},
			{Name: "installer-vm", Dir: dirs["installer-vm"], State: "stopped"},
			{Name: "recovery-vm", Dir: dirs["recovery-vm"], State: "stopped"},
		},
		Show: map[string]string{
			"normal-vm": "normal-vm\n  state      running\n  directory  " + dirs["normal-vm"] + "\n  cpus       4\n  memory     8G\n" +
				"  network    user, ssh on 127.0.0.1:2222\n",
			"installer-vm": "installer-vm\n  state      stopped\n  directory  " + dirs["installer-vm"] + "\n  cpus       4\n  memory     8G\n" +
				"  installer  " + filepath.Join(root, "InstallAssistant.img") + "\n",
			"recovery-vm": "recovery-vm\n  state      stopped\n  directory  " + dirs["recovery-vm"] + "\n  cpus       4\n  memory     8G\n",
		},
	}
	raw, _ := json.Marshal(data)
	if err := os.WriteFile(filepath.Join(cfg.XDGDataDir(), fakeCtlFixture), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return NewReimsMacOSDriver(func() config.Config { return cfg }, Options{LegacyRuntime: true})
}

func TestReimsMacOSDriverImplementsTheDriverContracts(t *testing.T) {
	var d any = NewReimsMacOSDriver(func() config.Config { return config.Config{} })
	checks := map[string]bool{}
	_, checks["Driver"] = d.(driver.Driver)
	_, checks["ActionDriver"] = d.(driver.ActionDriver)
	_, checks["SnapshotDriver"] = d.(driver.SnapshotDriver)
	_, checks["CloneDriver"] = d.(driver.CloneDriver)
	_, checks["DiskDriver"] = d.(driver.DiskDriver)
	_, checks["LogDriver"] = d.(driver.LogDriver)
	_, checks["PhaseReporter"] = d.(driver.PhaseReporter)
	_, checks["DriverMetadata"] = d.(driver.DriverMetadata)
	for name, ok := range checks {
		if !ok {
			t.Errorf("ReimsMacOSDriver does not implement %s", name)
		}
	}
	drv := d.(driver.Driver)
	if drv.ID() != driver.BuiltinReimsMacOSDriverID {
		t.Fatalf("ID = %q", drv.ID())
	}
	caps := drv.Capabilities()
	for _, want := range []string{driver.CapSnapshot, driver.CapCowClone, driver.CapResize, driver.CapQMP, driver.CapSSH, driver.CapGuestTools, driver.CapAffinity, driver.CapOpenCore, driver.CapRecovery} {
		if !slices.Contains(caps, want) {
			t.Errorf("capabilities %v lack %q", caps, want)
		}
	}
	if slices.Contains(caps, driver.CapHosted) {
		t.Errorf("a process-managed macOS driver declares %q", driver.CapHosted)
	}
	md := d.(driver.DriverMetadata)
	endpoint := "qmp"
	if useFyRunMacOS() {
		endpoint = "fyrun"
	}
	if md.PasteCombo() != "meta_l+v" || md.ConsoleEndpoint() != endpoint || md.Keymap() != "" {
		t.Errorf("metadata = %q %q %q", md.PasteCombo(), md.ConsoleEndpoint(), md.Keymap())
	}
}

func TestReimsMacOSDriverListAndShowDescribeTheGuest(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	ctx := context.Background()

	vms, err := d.List(ctx)
	if err != nil || len(vms) != 3 {
		t.Fatalf("List = %d VMs, %v", len(vms), err)
	}
	for _, vm := range vms {
		if vm.DriverID != driver.BuiltinReimsMacOSDriverID {
			t.Errorf("%s: DriverID = %q", vm.Name, vm.DriverID)
		}
		if vm.GuestOS == nil || vm.GuestOS.Family != driver.GuestFamilyMacOS || vm.GuestOS.Arch != "x86_64" {
			t.Errorf("%s: GuestOS = %+v, want macos x86_64", vm.Name, vm.GuestOS)
		}
	}

	normal, err := d.Show(ctx, "normal-vm")
	if err != nil {
		t.Fatal(err)
	}
	if normal.GuestOS == nil || normal.GuestOS.Family != driver.GuestFamilyMacOS || normal.State != "running" {
		t.Fatalf("Show(normal-vm) = %+v", normal)
	}
	if normal.SSHPort != 2222 {
		t.Fatalf("SSHPort = %d, want 2222", normal.SSHPort)
	}
	var ssh *driver.VMEndpoint
	for i := range normal.Endpoints {
		if normal.Endpoints[i].Kind == driver.EndpointSSH {
			ssh = &normal.Endpoints[i]
		}
	}
	if ssh == nil || ssh.Port != 2222 || !ssh.Ready {
		t.Fatalf("ssh endpoint = %+v in %+v", ssh, normal.Endpoints)
	}

	wantPhase := map[string]string{
		"normal-vm":    driver.PhaseNormal,
		"installer-vm": driver.PhaseInstaller,
		"recovery-vm":  driver.PhaseRecovery,
	}
	for name, want := range wantPhase {
		info, err := d.Show(ctx, name)
		if err != nil || info.Phase != want {
			t.Errorf("Show(%s).Phase = %q, %v; want %q", name, info.Phase, err, want)
		}
		if got, err := d.Phase(ctx, name); err != nil || got != want {
			t.Errorf("Phase(%s) = %q, %v; want %q", name, got, err, want)
		}
	}

	if _, err := d.Show(ctx, "does-not-exist"); err == nil {
		t.Error("Show of a missing VM succeeded")
	}
	if _, err := d.Phase(ctx, "does-not-exist"); err == nil {
		t.Error("Phase of a missing VM succeeded")
	}
}
