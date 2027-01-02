package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Nwflower/reims-go/pkg/drivertest/graphics"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestIsolatedCloseRequiresLaunchingDesktop(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_FIRST_RUN", "1")
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	t.Setenv("REIMS_GO_VM_CLOSE_PID", "")
	lock, err := corectl.AcquireInstanceLock(corectl.IsolatedCloseID(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	var calls atomic.Int32
	err = lock.Start(corectl.Options{AppVersion: "v1", DataRoot: func() string { return root },
		CloseVM: func(_ context.Context, name, dir string) error {
			if name != "vm" || dir != root {
				return errors.New("wrong target")
			}
			calls.Add(1)
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if ForwardVMClose("vm", root) {
		t.Fatal("missing desktop PID accepted")
	}
	t.Setenv("REIMS_GO_VM_CLOSE_PID", fmt.Sprint(os.Getpid()))
	if ForwardVMClose("vm", t.TempDir()) || !ForwardVMClose("vm", root) || calls.Load() != 1 {
		t.Fatal("isolated close was not scoped to the launching desktop")
	}
}

func TestCoreBeforeLegacyHandoff(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, root)
	}
	if InstanceID != corectl.DefaultInstanceID && InstanceID != corectl.DefaultInstanceID+"-dev" {
		t.Fatal("update discovery ID differs from CLI")
	}
	calls := 0
	legacy := func() (bool, error) { calls++; return true, nil }
	reject := func(*corectl.Client) error { return errors.New("rejected") }
	if ok, err := forwardCore(t.Context(), reject, legacy); err != nil || !ok || calls != 1 {
		t.Fatalf("legacy fallback %v %v %d", ok, err, calls)
	}
	lock, err := corectl.AcquireInstanceLock(InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := forwardCore(t.Context(), reject, legacy); err == nil || calls != 1 {
		t.Fatal("unpublished lock downgraded")
	}
	closed := make(chan string, 1)
	second := make(chan corectl.SecondInstance, 1)
	err = lock.Start(corectl.Options{AppVersion: "v1", DataRoot: func() string { return root },
		CloseVM: func(_ context.Context, name, dir string) error {
			if dir != root {
				return errors.New("wrong close root")
			}
			closed <- name
			return nil
		},
		SecondInstance: func(_ context.Context, req corectl.SecondInstance) error { second <- req; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forwardCore(t.Context(), reject, legacy); err == nil || calls != 1 {
		t.Fatal("Core rejection downgraded")
	}
	if !ForwardVMClose("vm1") || <-closed != "vm1" {
		t.Fatal("close not forwarded")
	}
	args := []string{"--start-vm=vm1"}
	if ok, err := ForwardSecondInstance(t.Context(), args); err != nil || !ok {
		t.Fatalf("forward %v %v", ok, err)
	}
	wd, _ := os.Getwd()
	if got := <-second; !slices.Equal(got.Args, (WindowArgs{DataRoot: root, StartVM: "vm1"}).Args()) || got.WorkingDirectory != wd {
		t.Fatal(got)
	}
	// Exercise both takeover outcomes with a live incumbent. The transport
	// is independently selected again, since the old process may have exited.
	for _, failure := range []error{nil, errors.New("takeover failed")} {
		var reported error
		handled, err := TakeoverOrForward(uint32(os.Getpid()), WindowArgs{}, func(pid uint32, args []string, owner func() uint32) (bool, error) {
			w, ok := ParseWindowArgs(args)
			if !ok || !w.TakeoverRelaunch || pid != owner() {
				t.Fatal("invalid takeover target")
			}
			return false, failure
		}, func(err error) { reported = err })
		if err != nil || !handled || reported != failure || len(second) != 1 {
			t.Fatalf("incumbent bypassed: %v, %v", handled, err)
		}
		if got := <-second; len(got.Args) != 0 {
			t.Fatal("forwarded takeover relaunch", got)
		}
	}
	if DesktopWindowPID() != uint32(os.Getpid()) {
		t.Fatal("wrong desktop owner")
	}
}

func TestIsolatedAndMismatchedDesktopHandoffs(t *testing.T) {
	installed, isolated := t.TempDir(), t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, installed)
	}
	t.Setenv("REIMS_GO_DATA_ROOT", isolated)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(isolated, "location.json"))
	for _, root := range []string{installed, isolated} {
		if err := os.MkdirAll(filepath.Join(root, "data", "reims-ctl", "vms", "same"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := corectl.AcquireInstanceLock(InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	var probes, calls atomic.Int32
	err = lock.Start(corectl.Options{AppVersion: "v1", DataRoot: func() string { probes.Add(1); return installed },
		SecondInstance: func(context.Context, corectl.SecondInstance) error { calls.Add(1); return nil },
		CloseVM:        func(context.Context, string, string) error { calls.Add(1); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataRoot: isolated}
	for _, first := range []bool{false, true} {
		t.Setenv("REIMS_GO_FIRST_RUN", "0")
		if first {
			t.Setenv("REIMS_GO_FIRST_RUN", "1")
		}
		before := probes.Load()
		for _, w := range []WindowArgs{{StartVM: "same"}, {ResumeVM: "same", DataRoot: isolated}} {
			ok, err := forwardSecond(t.Context(), w.Args(), func() (bool, error) { t.Fatal("legacy fallback"); return false, nil })
			if first && (ok || err != nil) || !first && err == nil {
				t.Fatalf("first=%v, sent=%v, err=%v", first, ok, err)
			}
			if windowHandoffWorks && runInWindow(t.Context(), cfg, "linux", "same", w.ResumeVM != "", true) == nil {
				t.Fatal("cross-root launch")
			}
		}
		if ForwardVMClose("same", isolated) || calls.Load() != 0 {
			t.Fatal("cross-root VM operation")
		}
		if first {
			if ok, err := ForwardSecondInstance(t.Context(), nil); ok || err != nil || DesktopWindowPID() != 0 || WindowForUpdate() != 0 || canHandoffDataRoot(isolated) || probes.Load() != before {
				t.Fatal("isolated CLI discovered desktop")
			}
		}
	}
}

func TestVMCommandsRespectFreeze(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	release, err := config.FreezeVMAdmission(t.Context(), cfg.DataRoot, "native")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, sub := range []string{"create", "import", "set", "start", "native-handoff", "watch-install", "stop", "suspend", "resume", "discard-suspend", "delete", "eject", "type", "resize", "compact", "provision", "autoinstall"} {
		if err := cmdVM(cfg, i18n.ZhCN, []string{sub, "resume"}, false); !errors.Is(err, config.ErrVMAdmissionFrozen) {
			t.Errorf("%s: %v", sub, err)
		}
	}
	if vmMutation([]string{"list"}) || vmMutation([]string{"autoinstall", "status"}) {
		t.Fatal("read-only commands must remain available")
	}
}

func TestFrozenListDoesNotModifyLibrary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "library")
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "settings", "location.json"))
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	for name, content := range map[string]string{
		"plugins/state.json": `{"schema":1,"plugins":{"builtin.install-guide":{"enabled":true}}}`,
		"data/reims-ctl/vms/guest/" + plugin.ArgLedgerFileName: `{"version":1,"owners":{"builtin.install-guide":[]}}`,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	release, err := config.FreezeVMAdmission(t.Context(), root, "native")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	snapshot := librarySnapshot(t, base)
	before := snapshot()
	for _, args := range [][]string{{"vm", "list"}, {"--data-root", root, "vm", "list"}, {"vm", "autoinstall", "list"}} {
		if _, err := run(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if got := snapshot(); !maps.Equal(before, got) {
			for path, value := range got {
				if before[path] != value {
					t.Errorf("%v changed %s: %q -> %q", args, path, before[path], value)
				}
			}
			t.Fatalf("%v changed library (%d -> %d entries)", args, len(before), len(got))
		}
	}
}

func librarySnapshot(t *testing.T, base string) func() map[string]string {
	return func() map[string]string {
		files := map[string]string{}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Windows directory enumeration may cache a parent's write
			// timestamp from before its last child was created.
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			files[path] = info.ModTime().String()
			if !d.IsDir() && info.Size() > 0 {
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				files[path] += fmt.Sprintf("%x", sha256.Sum256(raw))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
}

// Exercise the actual sidecar handshake and control subprocess without a VM.
func TestMain(m *testing.M) {
	runProvisionFixture()
	root := os.Getenv("REIMS_TEST_INSPECT_ROOT")
	if root == "" {
		os.Exit(m.Run())
	}
	if filepath.Base(os.Args[0]) == "fixture.exe" {
		srv := pluginsdk.New()
		srv.Handle("driver/list", func(context.Context, json.RawMessage) (any, error) {
			fmt.Fprintln(os.Stderr, "inspection")
			return map[string]any{"vms": []driver.VMInfo{{Name: "external", State: "running"}}}, nil
		})
		_ = srv.Serve(context.Background())
		return
	}
	if len(os.Args) < 2 || os.Getenv("REIMS_CTL_INSPECT_ONLY") != "1" || os.Getenv("REIMS_CTL_QEMU") == "" {
		os.Exit(3)
	}
	switch os.Args[1] {
	case "list":
		_ = json.NewEncoder(os.Stdout).Encode([]driver.VMListItem{
			{Name: "normal", State: "running", Dir: root},
			{Name: "recovery", State: "running", Dir: filepath.Join(root, "recovery")},
		})
	case "show":
		fmt.Println("State: running")
	default:
		os.Exit(4)
	}
}

func TestFrozenQueryMatchesDriverInventory(t *testing.T) {
	useVGPUInstaller(t)
	root := t.TempDir()
	cfg := &config.Config{DataRoot: root}
	t.Setenv("REIMS_TEST_INSPECT_ROOT", root)
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		fyDir := filepath.Join(cfg.RuntimesDir(), rt.FyRunKind, "test")
		write(filepath.Join(fyDir, "bin", "fyrun.exe"), []byte("engine"))
		write(filepath.Join(fyDir, "bin", "reims_vgpu_c.dll"), []byte("vgpu"))
		write(filepath.Join(fyDir, "share", "ReimsGraphics.rom"), []byte("rom"))
		graphics.Write(t, fyDir, "v1")
		write(filepath.Join(fyDir, "manifest.json"), []byte(fmt.Sprintf(
			`{"kind":%q,"commit":"test","runtime_api":%q,"platform":%q,"capabilities":[%q]}`,
			rt.FyRunKind, rt.FyRunRuntimeAPI, rt.HostRuntimePlatform(), rt.FyRunMacOSCapability,
		)))
		store := registry.Store{Dir: registry.Dir(root)}
		createdAt, _ := host.ProcessCreateTime(uint32(os.Getpid()))
		for _, vm := range []struct {
			name, dir string
		}{
			{"normal", filepath.Join(root, "normal")},
			{"recovery", filepath.Join(root, "recovery")},
		} {
			write(filepath.Join(vm.dir, "vm.toml"), []byte(fmt.Sprintf(
				"name = %q\nprofile = \"q35-x86_64\"\ncpus = 4\nmemory_mib = 8192\ndisk = \"disk.qcow2\"\n\n[q35]\nopencore = \"opencore.qcow2\"\nfirmware_code = \"OVMF_CODE.fd\"\nfirmware_vars = \"OVMF_VARS.fd\"\ndisk_controller = \"nvme\"\n",
				vm.name,
			)))
			stateRaw, err := json.Marshal(fyrun.RuntimeState{
				PID:       os.Getpid(),
				CreatedAt: createdAt,
				Endpoint:  fyrun.ControlEndpoint(vm.dir),
			})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(vm.dir, "fyrun.state.json"), stateRaw)
			if err := store.RegisterVM(t.Context(), vm.name, vm.dir); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(root, "recovery", ".reims-go-recovery-picker"), []byte("on"))
	} else {
		inst := rt.Installed{Dir: filepath.Join(cfg.RuntimesDir(), "test")}
		write(inst.ControlPath(), self)
		write(filepath.Join(inst.Dir, "manifest.json"), []byte(`{"commit":"test","capabilities":["vm-suspend"]}`))
		write(filepath.Join(root, "recovery", ".reims-go-recovery-picker"), []byte("on"))
	}
	dev := t.TempDir()
	write(filepath.Join(dev, "fixture.exe"), self)
	write(filepath.Join(dev, "plugin.json"), []byte(`{
	"schema":1,"id":"vendor.guest","version":"1.0.0","name":{"en-US":"Guest"},
	"engines":{"pluginApi":"^1.0.0"},"entry":{"sidecar":"fixture.exe"},"permissions":["driver:vm"],
	"contributes":{"guestDrivers":[{"id":"vendor.driver.lab","name":{"en-US":"Lab"},"runtimeKind":"external"}]}}`))
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	if _, err := mgr.LinkDev(t.Context(), dev); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Enable(t.Context(), "vendor.guest", true); err != nil {
		t.Fatal(err)
	}
	want, err := router.ListAllVMs(t.Context())
	if err != nil || len(want) != 3 {
		t.Fatalf("full list %+v %v", want, err)
	}
	mgr.Close()
	if err := os.Remove(cfg.TempDir()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Remove(mgr.Layout().DataDir("vendor.guest")); err != nil {
		t.Fatal(err)
	}
	thaw, err := config.FreezeVMAdmission(t.Context(), root, "native")
	if err != nil {
		t.Fatal(err)
	}
	defer thaw()
	snapshot := librarySnapshot(t, root)
	before := snapshot()
	got, err := listReadOnlyVMs(t.Context(), cfg)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("query %+v %v want %+v", got, err, want)
	}
	for _, vm := range got {
		if vm.Name == "external" && vm.DriverID == "vendor.driver.lab" {
			continue
		}
		phase := map[string]string{"normal": driver.PhaseNormal, "recovery": driver.PhaseRecovery}[vm.Name]
		// Only the legacy fixture advertises suspend. The FyRun stub has no
		// live handshake and its Q35 declaration is not a suspend capability.
		wantSuspend := runtime.GOOS != "windows" || runtime.GOARCH != "amd64"
		if phase == "" || vm.Phase != phase || slices.Contains(vm.Capabilities, driver.CapSuspend) != wantSuspend {
			t.Fatalf("missing driver details: %+v", vm)
		}
	}
	if _, err := run([]string{"--data-root", root, "vm", "list"}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, snapshot()) {
		t.Fatal("read-only driver query modified the library")
	}
}

func TestQueryRuntimeEnvironmentParity(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	inst := rt.Installed{Dir: t.TempDir(), BundledWith: "test", Spec: rt.KindSpec{Kind: "custom", ControlQemuEnv: "CUSTOM_QEMU", UtilityExecutable: "custom-util"}}
	lib := filepath.Join(inst.Dir, "lib")
	if err := os.Mkdir(lib, 0700); err != nil {
		t.Fatal(err)
	}
	got := rt.BuildChildEnvReadOnly(cfg, inst)
	if _, err := os.Stat(cfg.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created tmp", err)
	}
	if !slices.Equal(got, rt.BuildChildEnv(cfg, inst)) || !slices.Contains(got, "CUSTOM_QEMU="+inst.QemuPath()) || !slices.Contains(got, "REIMS_CTL_UTIL="+inst.UtilityPath()) {
		t.Fatal("inspection environment differs from runtime")
	}
	if os.PathSeparator != '\\' && !slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, "LD_LIBRARY_PATH="+lib) }) {
		t.Fatal("missing library directory")
	}
}
