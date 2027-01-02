package macosdriver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func newColdDisplayDriver(t *testing.T, resolution, graphics string) (*ReimsMacOSDriver, string, func() string) {
	t.Helper()
	d := newFakeRuntimeDriver(t)
	d.opts.OwnerID = builtin.IDDriverReimsMacOS
	cfg := d.getConfig()
	dir := filepath.Join(cfg.DataRoot, "vms", "normal-vm")
	data := fakeCtlData{Show: map[string]string{
		"normal-vm": fmt.Sprintf("state  stopped\ndirectory  %s\ngraphics  %s\ndisplay  one, borderless\n", dir, graphics),
	}}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.XDGDataDir(), fakeCtlFixture), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"schema_version":2,"commit":"test-rt","kind":"reims-vgpu","runtime_api":"1.0.0","capabilities":["display-fixed-mode","vm-suspend","window-aspect-lock"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(cfg.XDGConfigDir(), "reims-ctl")
	t.Setenv("REIMS_CTL_CONFIG_DIR", registry)
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, "vms.toml"), []byte(fmt.Sprintf("[[vm]]\nname = 'normal-vm'\ndir = '%s'\n", dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	vmConfig := fmt.Sprintf("disk = 'system.qcow2'\n[display]\nresolution = %q\n", resolution)
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(vmConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(cfg.DataRoot, "display-calls.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_CTL_DISPLAY_LOG", logPath)
	t.Setenv("REIMS_VGPU_WINDOW_FIXED_MODE", "")
	t.Setenv("REIMS_VGPU_WINDOW_LOCK_ASPECT", "")
	t.Setenv("REIMS_VGPU_WINDOW_SCREENS", "")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return d, dir, func() string {
		t.Helper()
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(log)
	}
}

func TestDriverColdStartAutoResolution(t *testing.T) {
	for _, tc := range []struct {
		name, initial, graphics  string
		auto, primaryOnly        bool
		target, want, adjustedTo string
	}{
		{"changed", "3840x2160", "reims-vgpu", true, false, "", "set normal-vm --resolution 5120x2880\nstart normal-vm fixed=1\n", "5120x2880"},
		{"already current", "5120x2880", "reims-vgpu", true, false, "", "start normal-vm fixed=1\n", ""},
		{"disabled", "3840x2160", "reims-vgpu", false, false, "", "start normal-vm fixed=\n", ""},
		{"SVGA", "3840x2160", "vmware-svga", true, false, "", "start normal-vm fixed=\n", ""},
		{"desktop secondary", "3840x2160", "reims-vgpu", true, false, "secondary", "set normal-vm --resolution 3200x2000\nstart normal-vm fixed=\n", "3200x2000"},
		{"already current with uppercase separator", "3200X2000", "reims-vgpu", true, false, "secondary", "start normal-vm fixed=\n", ""},
		{"direct CLI primary", "3840x2160", "reims-vgpu", true, true, "secondary", "set normal-vm --resolution 5120x2880\nstart normal-vm fixed=1\n", "5120x2880"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, tc.initial, tc.graphics)
			if _, err := vmstart.SaveVMDisplay(dir, vmstart.VMDisplayConfig{TargetDisplay: tc.target, AutoResolution: tc.auto}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.primaryOnly {
				ctx = vmstart.WithPrimaryDisplayOnly(ctx)
			}
			var log bytes.Buffer
			req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm"), Stdout: &log}
			if _, err := d.startWithHost(ctx, req, coldDisplayHost); err != nil {
				t.Fatal(err)
			}
			if got := commands(); got != tc.want {
				t.Fatalf("reims-ctl = %q, want %q", got, tc.want)
			}
			if tc.adjustedTo == "" && strings.Contains(log.String(), "Auto-adjusted display resolution") ||
				tc.adjustedTo != "" && !strings.Contains(log.String(), "Auto-adjusted display resolution to "+tc.adjustedTo+".") {
				t.Fatalf("VM log = %q", log.String())
			}
		})
	}
}

func coldDisplayHost(string) host.Report {
	return host.Report{WHPX: host.WHPXReady, Displays: []host.DisplayInfo{
		{Name: "secondary", Width: 3200, Height: 2000, ScalePct: 200},
		{Name: "primary", Width: 3840, Height: 2160, ScalePct: 150, Primary: true},
	}}
}

func TestDriverColdStartAspectLock(t *testing.T) {
	for _, tc := range []struct {
		name, graphics     string
		capable, requested bool
		want               bool
	}{
		{"borderless", "reims-vgpu", true, true, true},
		{"disabled", "reims-vgpu", true, false, false},
		{"legacy runtime", "reims-vgpu", false, true, false},
		{"SVGA", "vmware-svga", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1234x876", tc.graphics)
			if !tc.capable {
				cfg := d.getConfig()
				manifest := filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime, "manifest.json")
				if err := os.WriteFile(manifest, []byte(`{"schema_version":2,"commit":"test-rt","kind":"reims-vgpu","runtime_api":"1.0.0","capabilities":[]}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := vmstart.SaveVMLockAspectRatio(dir, tc.requested); err != nil {
				t.Fatal(err)
			}
			pid := os.Getpid()
			if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := vmstart.SaveNativeAspectLockRuntime(dir, vmstart.NativeAspectLockRuntime{PID: pid, CreatedAt: 1}); err != nil {
				t.Fatal(err)
			}
			req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			result, err := d.startWithHost(t.Context(), req, coldDisplayHost)
			if err != nil || result.NativeWindowAspectLock != tc.want || strings.Contains(commands(), " aspect=1") != tc.want {
				t.Fatalf("launch native aspect lock = %t, commands %q, err %v, want %t", result.NativeWindowAspectLock, commands(), err, tc.want)
			}
			record, err := vmstart.ReadNativeAspectLockRuntime(dir)
			if tc.want {
				createdAt, ok := host.ProcessCreateTime(uint32(pid))
				if err != nil || record.PID != pid || record.CreatedAt != createdAt || runtime.GOOS == "windows" && (!ok || createdAt == 0) {
					t.Fatalf("native launch identity = %+v, %v; want PID %d and creation time %d", record, err, pid, createdAt)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("non-native launch retained an old record: %+v, %v", record, err)
			}
		})
	}
}

func TestDriverColdStartHonorsDirectScreenOverride(t *testing.T) {
	const primaryStart = "set normal-vm --resolution 5120x2880\nstart normal-vm fixed=1\n"
	const secondaryStart = "set normal-vm --resolution 3200x2000\nstart normal-vm fixed=\n"
	for _, tc := range []struct {
		name, parent, configured, want string
	}{
		{name: "parent process", parent: "1", want: secondaryStart},
		{name: "VM extra_env only", configured: "[extra_env]\nREIMS_VGPU_WINDOW_SCREENS = '1'\n", want: secondaryStart},
		{name: "VM extra_env overrides parent", parent: "0", configured: "[extra_env]\nREIMS_VGPU_WINDOW_SCREENS = '1'\n", want: secondaryStart},
		{name: "VM env table is ignored", parent: "0", configured: "[env]\nREIMS_VGPU_WINDOW_SCREENS = '1'\n", want: primaryStart},
		{name: "empty VM extra_env overrides parent", parent: "1", configured: "[extra_env]\nREIMS_VGPU_WINDOW_SCREENS = ''\n", want: primaryStart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "3840x2160", "reims-vgpu")
			if _, err := vmstart.SaveVMDisplay(dir, vmstart.VMDisplayConfig{AutoResolution: true, TargetDisplay: "primary"}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REIMS_VGPU_WINDOW_SCREENS", tc.parent)
			if tc.configured != "" {
				content := "disk = 'system.qcow2'\n[display]\nresolution = '3840x2160'\n" + tc.configured
				if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := vmstart.WithPrimaryDisplayOnly(t.Context())
			req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			if _, err := d.startWithHost(ctx, req, coldDisplayHost); err != nil {
				t.Fatal(err)
			}
			if got := commands(); got != tc.want {
				t.Fatalf("reims-ctl = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrepareColdStartDisplayUsesMatchingConfiguredResolution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("[display]\nresolution = '3200X2000'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := vmstart.SaveVMAutoResolution(dir, true); err != nil {
		t.Fatal(err)
	}
	cur := reims.VMDetail{Directory: dir, Name: "test-vm", State: "stopped", Borderless: true, Resolution: "1920x1080"}
	c := &reims.Client{DisplayFixedMode: true}
	displays := []host.DisplayInfo{{Primary: true, Width: 3200, Height: 2000, ScalePct: 200}}
	if _, err := PrepareColdStartDisplay(t.Context(), c, &cur, displays, io.Discard); err != nil {
		t.Fatal(err)
	}
	if cur.Resolution != "3200x2000" || slices.Contains(c.Env, "REIMS_VGPU_WINDOW_FIXED_MODE=1") {
		t.Fatalf("resolution = %q, env = %v", cur.Resolution, c.Env)
	}
}

func TestColdStartSyncsPerDisplayResolutions(t *testing.T) {
	for _, tc := range []struct {
		name, raw, resolution string
		borderless            bool
		displays              []host.DisplayInfo
	}{
		{"windowed", "3200x1800,2560x1440", "3200x1800", false, []host.DisplayInfo{
			{Primary: true, Width: 3840, Height: 2160, ScalePct: 150},
		}},
		{"borderless", "2560x1440,1280x800", "1920x1080", true, []host.DisplayInfo{
			{Primary: true, Width: 1920, Height: 1080, ScalePct: 100},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, tc.raw, "reims-vgpu")
			if _, err := vmstart.SaveVMAutoResolution(dir, true); err != nil {
				t.Fatal(err)
			}
			c, err := d.client()
			if err != nil {
				t.Fatal(err)
			}
			cur := reims.VMDetail{Name: "normal-vm", Directory: dir, State: "stopped", Graphics: "reims-vgpu", Resolution: tc.resolution, Borderless: tc.borderless, Displays: 2}
			if _, err := PrepareColdStartDisplay(t.Context(), c, &cur, tc.displays, io.Discard); err != nil {
				t.Fatal(err)
			}
			if got, want := commands(), "set normal-vm --resolution "+tc.resolution+"\n"; got != want {
				t.Fatalf("reims-ctl = %q, want %q", got, want)
			}
		})
	}
}

func TestColdStartStopsWhenAutoResolutionSetFails(t *testing.T) {
	d, dir, commands := newColdDisplayDriver(t, "3840x2160", "reims-vgpu")
	if _, err := vmstart.SaveVMAutoResolution(dir, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_CTL_FAIL_RESOLUTION", "1")
	req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
	if _, err := d.startWithHost(t.Context(), req, coldDisplayHost); err == nil || !strings.Contains(err.Error(), "apply automatic display resolution") {
		t.Fatalf("start = %v, want automatic resolution error", err)
	}
	if got := commands(); got != "set normal-vm --resolution 5120x2880\n" {
		t.Fatalf("reims-ctl = %q, want only the failed resolution write", got)
	}
}

func TestSuspendResumeDoesNotSyncAutoResolution(t *testing.T) {
	d, dir, commands := newColdDisplayDriver(t, "1234x876", "reims-vgpu")
	t.Setenv("REIMS_TEST_CTL_START_HELP", "    --incoming")
	if _, err := vmstart.SaveVMDisplay(dir, vmstart.VMDisplayConfig{AutoResolution: true, LockAspectRatio: true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_CTL_FAIL_START", "1")
	disk := filepath.Join(dir, "system.qcow2")
	for _, path := range []string{disk, reims.SuspendStatePath(dir) + ".tmp"} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vmConfig := filepath.Join(dir, "vm.toml")
	before, err := os.ReadFile(vmConfig)
	if err != nil {
		t.Fatal(err)
	}
	ref := driver.NewVMRef(d.ID(), "normal-vm")
	c, active, err := d.startClient()
	if err != nil {
		t.Fatal(err)
	}
	detail, err := c.Show(t.Context(), ref.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reims.SealSuspend(detail, active, []string{disk}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	_, startErr := d.startWithHost(t.Context(), driver.StartRequest{Ref: ref, Stderr: &stderr}, coldDisplayHost)
	_, resumeErr := d.resumeWithHost(t.Context(), driver.ResumeRequest{Ref: ref, Stdout: io.Discard, Stderr: &stderr}, coldDisplayHost)
	for _, err := range []error{startErr, resumeErr} {
		if err == nil {
			t.Fatalf("resume = %v, want incoming launch error after fingerprint validation", err)
		}
	}
	if after, err := os.ReadFile(vmConfig); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("resume changed vm.toml: %q, %v", after, err)
	}
	if runtime.GOOS != "windows" {
		assertUnsupportedIncoming(t, dir, commands, startErr)
		assertUnsupportedIncoming(t, dir, commands, resumeErr)
		return
	}
	if strings.Count(stderr.String(), "fixture stopped at incoming launch") != 2 {
		t.Fatalf("resume did not reach both incoming launches: %q, start error: %v, resume error: %v", stderr.String(), startErr, resumeErr)
	}
	if got := commands(); got != strings.Repeat("start normal-vm --incoming fixed=1 aspect=1\n", 2) {
		t.Fatalf("resume commands = %q, want two aspect-locked incoming starts", got)
	}
}

func TestNonNativeResumeClearsAspectLockRecord(t *testing.T) {
	d, dir, commands := newColdDisplayDriver(t, "1234x876", "reims-vgpu")
	t.Setenv("REIMS_TEST_CTL_START_HELP", "--incoming")
	cfg := d.getConfig()
	t.Chdir(cfg.DataRoot)
	cfg.DataRoot = "."
	d.getConfig = func() config.Config { return cfg }
	serveIncoming(t, d, dir, "success")
	c, active, err := d.startClient()
	if err != nil {
		t.Fatal(err)
	}
	detail, err := c.Show(t.Context(), "normal-vm")
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "system.qcow2")
	for _, path := range []string{disk, reims.SuspendStatePath(dir) + ".tmp"} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reims.SealSuspend(detail, active, []string{disk}); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	createdAt, _ := host.ProcessCreateTime(uint32(pid))
	if err := vmstart.SaveNativeAspectLockRuntime(dir, vmstart.NativeAspectLockRuntime{PID: pid, CreatedAt: createdAt}); err != nil {
		t.Fatal(err)
	}

	result, err := d.resumeLocked(t.Context(), c, active, detail, nil, io.Discard, io.Discard, coldDisplayHost)
	if _, err := vmstart.ReadNativeAspectLockRuntime(dir); !os.IsNotExist(err) {
		t.Fatalf("non-native resume retained an old record: %v", err)
	}
	if runtime.GOOS != "windows" {
		assertUnsupportedIncoming(t, dir, commands, err)
		return
	}
	if err != nil || result.NativeWindowAspectLock || strings.Contains(commands(), " aspect=1") {
		t.Fatalf("non-native resume = %+v, %v, commands %q", result, err, commands())
	}
	checkIncomingCommands(t, dir, "qmp_capabilities query-status query-block migrate-set-capabilities migrate-set-parameters migrate-incoming query-migrate cont")
	if reims.HasSuspendState(dir) || commands() != "start normal-vm --incoming fixed=1\n" {
		t.Fatalf("snapshot consumption or launch commands after successful resume: %q", commands())
	}
}

func TestCleanStaleSuspendBeforeStart(t *testing.T) {
	for _, tt := range []struct {
		name      string
		state     string
		staged    bool
		directory bool
		wantClean bool
	}{
		{name: "cold start", state: "stopped", wantClean: true},
		{name: "recoverable snapshot", state: "stopped", staged: true},
		{name: "running VM", state: "running"},
		{name: "directory blocks startup", state: "stopped", directory: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			state := reims.SuspendStatePath(dir) + ".tmp"
			if tt.directory {
				if err := os.Mkdir(state, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(state, []byte("snapshot data"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.staged {
				if err := os.WriteFile(reims.SuspendMetaPath(dir)+".tmp", []byte("metadata"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			suspended, cleanupErr := prepareColdStart(t.Context(), reims.VMDetail{Directory: dir, State: tt.state}, "", &out, &stderr)
			if suspended != tt.staged {
				t.Fatalf("prepare = suspended %t, want %t", suspended, tt.staged)
			}
			st, err := os.Lstat(state)
			if tt.wantClean {
				if !os.IsNotExist(err) || !strings.Contains(out.String(), "Removed 1 stale suspend file") {
					t.Fatalf("cold start cleanup = %v, log = %q", err, out.String())
				}
			} else if err != nil || st.IsDir() != tt.directory || out.Len() != 0 {
				t.Fatalf("expected artifact to remain: %v, %v, log = %q", st, err, out.String())
			}
			if tt.directory {
				if !errors.Is(cleanupErr, reims.ErrSuspendArtifactsUncertain) {
					t.Fatalf("cleanup = %v, want inspection error", cleanupErr)
				}
			} else if cleanupErr != nil {
				t.Fatal(cleanupErr)
			}
			if stderr.Len() != 0 {
				t.Fatalf("unexpected cleanup warning = %q", stderr.String())
			}
			if tt.staged && !reims.HasSuspendState(dir) {
				t.Fatal("staged snapshot should remain recoverable")
			}
		})
	}
}

func TestCleanStaleSuspendBeforeStartPreservesPostmigrateState(t *testing.T) {
	for _, tt := range []struct {
		name, dir string
	}{
		{"own socket", "."},
		{"short socket for long VM directory", strings.Repeat("v", 100)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			cfg := config.Config{DataRoot: "data"}
			const name = "mac"
			if err := os.MkdirAll(tt.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			staged := reims.SuspendStatePath(tt.dir) + ".tmp"
			if err := os.WriteFile(staged, []byte("snapshot data"), 0o600); err != nil {
				t.Fatal(err)
			}
			socket := qmp.SocketPathForVM(tt.dir, name, cfg.TempDir())
			if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			if tt.dir != "." {
				if _, err := os.Lstat(qmp.SocketPath(tt.dir)); !os.IsNotExist(err) {
					t.Fatalf("unexpected VM directory socket: %v", err)
				}
			}
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintln(conn, `{"QMP":{}}`)
				sc := bufio.NewScanner(conn)
				if sc.Scan() {
					_, _ = fmt.Fprintln(conn, `{"return":{}}`)
				}
				if sc.Scan() {
					_, _ = fmt.Fprintln(conn, `{"return":{"running":false,"status":"postmigrate"}}`)
				}
			}()
			var out, stderr bytes.Buffer
			suspended, err := prepareColdStart(t.Context(), reims.VMDetail{Name: name, Directory: tt.dir, State: "stopped"}, cfg.TempDir(), &out, &stderr)
			if suspended || err == nil || !strings.Contains(err.Error(), "QEMU is still active (QMP status: postmigrate)") {
				t.Fatalf("cold start = suspended %t, %v, want active QEMU error", suspended, err)
			}
			if data, err := os.ReadFile(staged); err != nil || string(data) != "snapshot data" {
				t.Fatalf("staged state = %q, %v", data, err)
			}
		})
	}
}

func argKeys(in plugin.StartIntent) []string {
	keys := make([]string, 0, len(in.Args))
	for _, arg := range in.Args {
		keys = append(keys, arg.Key)
	}
	return keys
}

func TestDirectStartKeepsGuestToolsAndClearsDesktopReboot(t *testing.T) {
	const owner = "builtin.guest.macos"
	cfg := config.Config{DataRoot: t.TempDir()}
	rep := host.Report{NeedsColdRebootWorkaround: true}
	root := cfg.DataRoot
	tools := reims.MergeGuestToolsArgs("-cpu host", "tools.img")
	management, err := reims.GuestToolsNetworkUnixArgs(root, "out.sock", "in.sock")
	if err != nil {
		t.Fatal(err)
	}
	tools += " " + reims.JoinShellArgs(management)
	attached := qmp.MergeWin10RebootUnixArgs(tools, qmp.RebootSocketPath(root, cfg.TempDir(), "mac"))
	d := &ReimsMacOSDriver{opts: Options{OwnerID: owner}}
	intent := plugin.StartIntent{PluginID: owner}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &intent); err != nil {
		t.Fatal(err)
	}
	if len(intent.PostStart) != 0 || !slices.Contains(intent.ClearKeys, keyWin10ColdReboot) {
		t.Fatalf("direct start cold-reboot intent = %+v", intent)
	}
	for _, enabled := range []bool{true, false} {
		active := map[string]bool{owner: true, builtin.IDGuestTools: enabled}
		base := startBaseArgs(attached, false, active)
		out := plugin.ReconcileStartIntentsForDriver(base, &plugin.ArgLedger{}, active, owner, []plugin.StartIntent{intent})
		if strings.Contains(out.ExtraArgs, "-no-reboot") || strings.Contains(out.ExtraArgs, "reimstools-net") ||
			!strings.Contains(out.ExtraArgs, "-cpu host") ||
			reims.HasGuestToolsArgs(out.ExtraArgs) != enabled {
			t.Fatalf("Guest Tools enabled=%v: unexpected launch args %q", enabled, out.ExtraArgs)
		}
	}
}

func TestWHPXRetryLedgerHonoursDisableOnNextStart(t *testing.T) {
	const owner = "test.macos"
	const user = "-cpu host"
	dir := t.TempDir()
	enabled := true
	d := &ReimsMacOSDriver{opts: Options{OwnerID: owner, WHPXFallbackEnabled: func() bool { return enabled }}}
	ledger := &plugin.ArgLedger{}
	prepare := func(current string) (reims.CompatOptions, string) {
		in := plugin.StartIntent{PluginID: owner}
		compat := d.prepareWHPXFallback(config.Config{}, rt.Installed{}, dir, plugin.UserExtraArgs(current, ledger), host.Report{}, &in, ledger)
		out := plugin.ReconcileStartIntentsForDriver(current, ledger, nil, owner, []plugin.StartIntent{in})
		return compat, out.ExtraArgs
	}
	compat, args := prepare(user)
	if !compat.WHPXFallbackEnabled || compat.OnWHPXFallback == nil || args != user {
		t.Fatalf("unexpected initial fallback policy or arguments: enabled=%t, args=%q", compat.WHPXFallbackEnabled, args)
	}
	if err := compat.OnWHPXFallback(); err != nil {
		t.Fatal(err)
	}
	ledger, err := plugin.LoadArgLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if owned := ledger.Owners[owner]; len(owned) != 1 || owned[0].Key != keyKernelIrqchip {
		t.Fatalf("WHPX fallback ownership = %+v", ledger.Owners)
	}
	enabled = false
	compat, args = prepare(reims.MergeKernelIrqchipOffArgs(user))
	if compat.WHPXFallbackEnabled || args != user || len(ledger.Owners) != 0 {
		t.Fatalf("disabled fallback: enabled=%t args=%q ledger=%v", compat.WHPXFallbackEnabled, args, ledger.Owners)
	}
	manual := reims.MergeKernelIrqchipOffArgs(user)
	if _, args := prepare(manual); args != manual {
		t.Fatalf("manual setting changed to %q", args)
	}
}

func TestPrepareWorkaroundsHonourSettingsAndRuntime(t *testing.T) {
	whpx, cold := true, true
	d := &ReimsMacOSDriver{opts: Options{OwnerID: "test.macos", ManagedByDesktop: true,
		WHPXFallbackEnabled: func() bool { return whpx }, ColdRebootEnabled: func() bool { return cold }}}
	rep := host.Report{WHPXCaps: host.WHPXCapabilities{KernelIrqchipAvailable: true, NestedVirtProperty: false}}
	var in plugin.StartIntent
	d.prepareWHPXFallback(config.Config{}, rt.Installed{}, "", "", rep, &in, nil)
	if !slices.Equal(argKeys(in), []string{keyKernelIrqchip}) {
		t.Fatalf("WHPX args = %+v", in.Args)
	}
	for _, key := range []string{keyOfflineHelper, keyWin10ColdReboot} {
		in.ClearKeys = append(in.ClearKeys, key)
	}
	in = plugin.StartIntent{}
	compat := d.prepareWHPXFallback(config.Config{}, rt.Installed{Manifest: rt.Manifest{Capabilities: []string{"nested-virt-nonfatal"}}}, "", "", rep, &in, nil)
	if compat.WHPXFallbackEnabled || len(in.Args) != 0 || !slices.Contains(in.ClearKeys, keyKernelIrqchip) {
		t.Fatalf("capable runtime = %+v", in)
	}
	whpx = false
	in = plugin.StartIntent{}
	compat = d.prepareWHPXFallback(config.Config{}, rt.Installed{}, "", "", rep, &in, nil)
	if compat.WHPXFallbackEnabled || len(in.Args) != 0 {
		t.Fatalf("disabled WHPX fallback = %+v", in)
	}

	rep.NeedsColdRebootWorkaround = true
	root := t.TempDir()
	cfg := config.Config{DataRoot: root}
	in = plugin.StartIntent{}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &in); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(argKeys(in), keyWin10ColdReboot) || len(in.PostStart) != 1 {
		t.Fatalf("cold reboot = %+v", in)
	}
	cold = false
	in = plugin.StartIntent{}
	if err := d.prepareColdReboot(cfg, "mac", root, rep, &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Args) != 0 || len(in.PostStart) != 0 {
		t.Fatalf("disabled cold reboot = %+v", in)
	}
}

func TestNestedVirtFollowsTheVMSwitch(t *testing.T) {
	const owner = "test.macos"
	const owned = "-global driver=x86_64-cpu,property=vmx,value=on"
	dir := t.TempDir()
	rep := host.Report{WHPXCaps: host.WHPXCapabilities{NestedVMX: true}}
	prepare := func(userArgs string, rep host.Report) plugin.StartIntent {
		in := plugin.StartIntent{PluginID: owner}
		AppendNestedVirtIntent(&in, "en-US", dir, userArgs, rep)
		return in
	}
	if in := prepare("", rep); !slices.Contains(in.ClearKeys, keyNestedVirt) || len(in.Args) != 0 {
		t.Fatalf("switched off = %+v", in)
	}
	if err := os.WriteFile(filepath.Join(dir, ".reims-go-nested-virt.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if in := prepare("", rep); len(in.Warnings) != 1 || len(in.Args) != 0 {
		t.Fatalf("damaged switch = %+v", in)
	}

	if err := vmstart.SaveVMNestedVirt(dir, vmstart.VMNestedVirtConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if in := prepare("", host.Report{}); len(in.Args) != 0 || len(in.Warnings) != 1 {
		t.Fatalf("unsupported host = %+v", in)
	}
	if in := prepare("-accel whpx,kernel-irqchip=off", rep); len(in.Args) != 0 || len(in.Warnings) != 1 {
		t.Fatalf("userspace interrupt controller = %+v", in)
	}
	if in := prepare(owned, rep); len(in.Args) != 0 {
		t.Fatalf("user owns VMX argument = %+v", in)
	}
	in := prepare("", rep)
	if !slices.Equal(argKeys(in), []string{keyNestedVirt}) || !in.Args[0].Builtin ||
		in.Args[0].PluginID != owner || strings.Join(in.Args[0].Tokens, " ") != owned {
		t.Fatalf("switched on = %+v", in.Args)
	}

	const user = "-cpu host -machine kernel-irqchip=on"
	active := map[string]bool{owner: true}
	ledger := &plugin.ArgLedger{}
	on := plugin.ReconcileStartIntentsForDriver(user, ledger, active, owner, []plugin.StartIntent{in})
	if on.ExtraArgs != user+" "+owned {
		t.Fatalf("launch args with the switch on = %q", on.ExtraArgs)
	}
	// reims-ctl 3731afd-p3 quotes the property when returning extra args.
	readback := user + " -global 'driver=x86_64-cpu,property=vmx,value=on'"
	if got := plugin.UserExtraArgs(readback, ledger); got != user {
		t.Fatalf("what is left to the VM's own arguments = %q", got)
	}

	if err := vmstart.SaveVMNestedVirt(dir, vmstart.VMNestedVirtConfig{}); err != nil {
		t.Fatal(err)
	}
	off := plugin.ReconcileStartIntentsForDriver(readback, ledger, active, owner, []plugin.StartIntent{prepare("", rep)})
	if off.ExtraArgs != user {
		t.Fatalf("launch args after switching off = %q", off.ExtraArgs)
	}
}

func TestPrepareWHPXFallbackRetainsPersistedLedgerEntry(t *testing.T) {
	const owner = "test.macos"
	dir := t.TempDir()
	enabled := true
	d := &ReimsMacOSDriver{opts: Options{
		OwnerID:             owner,
		WHPXFallbackEnabled: func() bool { return enabled },
	}}
	rep := host.Report{
		Capabilities: host.Capabilities{Provider: host.ProviderWHPX},
		WHPXCaps:     host.WHPXCapabilities{KernelIrqchipAvailable: true, NestedVirtProperty: true},
	}
	cfg := config.Config{Locale: "en-US"}
	active := rt.Installed{}

	// First launch when probe says nested-virt works returns lazy fallback callback.
	ledger := &plugin.ArgLedger{Owners: map[string][]plugin.ArgFragment{}}
	in1 := plugin.StartIntent{PluginID: owner}
	compat1 := d.prepareWHPXFallback(cfg, active, dir, "", rep, &in1, ledger)
	if len(in1.Args) != 0 || !compat1.WHPXFallbackEnabled || compat1.OnWHPXFallback == nil {
		t.Fatalf("first launch = args %v compat %+v", in1.Args, compat1)
	}
	if err := compat1.OnWHPXFallback(); err != nil {
		t.Fatal(err)
	}

	// Next cold boot retains the persisted fallback without failing first.
	in2 := plugin.StartIntent{PluginID: owner}
	compat2 := d.prepareWHPXFallback(cfg, active, dir, "", rep, &in2, ledger)
	if len(in2.Args) != 1 || in2.Args[0].Key != keyKernelIrqchip || compat2.OnWHPXFallback != nil {
		t.Fatalf("second launch should reuse persisted fallback: args=%+v compat=%+v", in2.Args, compat2)
	}

	// Disabling the user switch still clears the persisted fallback cleanly.
	enabled = false
	in3 := plugin.StartIntent{PluginID: owner}
	compat3 := d.prepareWHPXFallback(cfg, active, dir, "", rep, &in3, ledger)
	if len(in3.Args) != 0 || !slices.Contains(in3.ClearKeys, keyKernelIrqchip) || compat3.WHPXFallbackEnabled {
		t.Fatalf("disabled switch must clear fallback: args=%+v clear=%v compat=%+v", in3.Args, in3.ClearKeys, compat3)
	}
}

func TestGuestToolsDisabledDropsStaleStartIntent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".reims-go-tools.json"), []byte(`{"integration_enabled":false,"shared_dir":"saved"}`), 0600); err != nil {
		t.Fatal(err)
	}
	network, err := reims.GuestToolsNetworkUnixArgs(dir, "out.sock", "in.sock")
	if err != nil {
		t.Fatal(err)
	}
	cur := reims.VMDetail{Directory: dir, ExtraArgs: reims.MergeGuestToolsArgs("-cpu host "+strings.Join(network, " "), "tools.img")}
	req := driver.StartRequest{ActivePlugins: map[string]bool{builtin.IDGuestTools: true}, Intents: []plugin.StartIntent{{PluginID: builtin.IDGuestTools, Env: map[string]string{"REIMS_GO_INPUT_TOKEN": "old"}, Args: []plugin.ArgFragment{{Key: "guest-tools-network", Tokens: network}}}}}
	filterGuestTools(&cur, &req, "")
	if strings.TrimSpace(cur.ExtraArgs) != "-cpu host" || len(req.Intents) != 1 || len(req.Intents[0].Env) != 0 || len(req.Intents[0].Args) != 0 || len(req.Intents[0].ClearKeys) != 2 {
		t.Fatalf("stale injection after disable: %q %+v", cur.ExtraArgs, req.Intents)
	}
}

func TestGuestToolsPersistedDenialOverridesStaleVMConfig(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	id := builtin.IDGuestTools
	key := driver.NewVMRef("", "mac").Key()
	store := plugin.NewStateStore(plugin.NewPluginsLayout(root).Root)
	if err := store.Save(&plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{id: {ID: id, Enabled: true, VMSettings: map[string]map[string]any{key: {builtin.IntegrationSetting: "false"}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".reims-go-tools.json"), []byte(`{"token":"`+strings.Repeat("x", 64)+`","integration_enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cur := reims.VMDetail{Name: "mac", Directory: dir, ExtraArgs: reims.MergeGuestToolsArgs("", "tools.img")}
	req := driver.StartRequest{ActivePlugins: map[string]bool{id: true}}
	if !builtin.GuestToolsAllowed(dir, cur.ExtraArgs) {
		t.Fatal("stale disk fixture was not enabled")
	}
	if filterGuestTools(&cur, &req, root) || reims.HasGuestToolsArgs(cur.ExtraArgs) {
		t.Fatal("durable denial lost after VM-local save failure")
	}
}

func TestGuestToolsProvisionRejectsOldToolMediaAfterDisable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".reims-go-tools.json"), []byte(`{"integration_enabled":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := installer.BuildProvisionDiskImage(dir, installer.ProvisionConfig{FullName: "Test User", AccountName: "testuser", Password: "example", Appearance: "auto", SLAAccepted: true, GuestTools: []installer.ProvisionGuestToolFile{{Name: "config", Mode: 0100600, Data: []byte("REIMS_HOST_URL=old")}}})
	if err != nil {
		t.Fatal(err)
	}
	d := &ReimsMacOSDriver{}
	var intent plugin.StartIntent
	if _, err := d.prepareOfflineHelper(t.Context(), config.Config{}, rt.Installed{}, reims.VMDetail{Directory: dir}, &intent); err == nil || !strings.Contains(err.Error(), "REIMSPROV") || len(intent.Args) != 0 {
		t.Fatal("stale installer admitted", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("provision data lost", err)
	}
}

func TestGuestToolsExplicitResumePreservesBlockedSnapshot(t *testing.T) {
	for _, media := range []string{"normal-vm-tools.img", installer.ProvisionImageFilename} {
		t.Run(media, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1234x876", "reims-vgpu")
			c, active, err := d.startClient()
			if err != nil {
				t.Fatal(err)
			}
			ref := driver.NewVMRef(d.ID(), "normal-vm")
			detail, err := c.Show(t.Context(), ref.Name)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, media)
			for _, file := range []string{path, reims.SuspendStatePath(dir) + ".tmp"} {
				if err := os.WriteFile(file, []byte("REIMS_HOST_URL=old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if media == installer.ProvisionImageFilename {
				detail.ExtraArgs = reims.MergeProvisionArgs("", path)
			} else {
				detail.ExtraArgs = reims.MergeGuestToolsArgs("", path)
			}
			if _, err := reims.SealSuspend(detail, active, []string{path}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".reims-go-tools.json"), []byte(`{"integration_enabled":false,"policy_gen":3}`), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = d.resumeWithHost(t.Context(), driver.ResumeRequest{Ref: ref}, coldDisplayHost)
			if err == nil || !strings.Contains(err.Error(), "Guest Tools") || !reims.HasSuspendState(dir) || commands() != "" {
				t.Fatalf("resume did not preserve blocked snapshot: %v, %q", err, commands())
			}
		})
	}
}

func TestGuestToolsLegacySealedImageMigration(t *testing.T) {
	for _, label := range []string{"REIMSTOOLS", "REIMSPROV"} {
		t.Run(label, func(t *testing.T) { checkLegacySealedImage(t, label) })
	}
}

func checkLegacySealedImage(t *testing.T, label string) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy-tools.img")
	token := strings.Repeat("a", 64)
	body := fmt.Sprintf("REIMS_HOST_URL='http://10.0.2.2:19847'\nREIMS_HOST_PORT='19847'\nREIMS_TOKEN='%s'\nREIMS_VM='legacy'\n", token)
	if label == "REIMSPROV" {
		var err error
		path, err = installer.BuildProvisionDiskImage(dir, installer.ProvisionConfig{FullName: "Test User", AccountName: "testuser", Password: "example", Appearance: "auto", SLAAccepted: true, GuestTools: []installer.ProvisionGuestToolFile{{Name: "config", Mode: 0100600, Data: []byte(body)}}})
		if err != nil {
			t.Fatal(err)
		}
	} else {
		file := installer.HFSFile{Name: "config", Mode: 0100600, Size: int64(len(body)), Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }}
		if err := installer.BuildHFSPlusDiskImage(path, label, []installer.HFSFile{file}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + ".policy"); !os.IsNotExist(err) {
		t.Fatal("legacy fixture has policy", err)
	}
	for _, name := range []string{filepath.Join(dir, "vm.toml"), reims.SuspendStatePath(dir) + ".tmp"} {
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	d := reims.VMDetail{Name: "legacy", Directory: dir, ExtraArgs: reims.MergeGuestToolsArgs("", path)}
	if label == "REIMSPROV" {
		d.ExtraArgs = reims.MergeProvisionArgs("", path)
	}
	active := rt.Installed{}
	if _, err := reims.SealSuspend(d, active, []string{path}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, token   string
		port          int
		enabled, want bool
	}{
		{"matching", token, 19847, true, true},
		{"disabled", token, 19847, false, false},
		{"changed token", strings.Repeat("b", 64), 19847, true, false},
		{"changed port", token, 19848, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := fmt.Sprintf(`{"vm_name":"legacy","token":"%s","port":%d}`, tc.token, tc.port)
			if err := os.WriteFile(filepath.Join(dir, ".reims-go-tools.json"), []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			err := checkResumeMedia(&reims.Client{}, active, d, tc.enabled)
			if (err == nil) != tc.want || !reims.HasSuspendState(dir) {
				t.Fatalf("legacy resume: %v", err)
			}
		})
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkResumeMedia(&reims.Client{}, active, d, true); err == nil || !reims.HasSuspendState(dir) {
		t.Fatal("changed fingerprint accepted")
	}
}

func TestAppendFyRunWindowEnv(t *testing.T) {
	dir := t.TempDir()
	if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
		t.Fatal(err)
	}
	displays := []host.DisplayInfo{{Primary: true, Width: 2560, Height: 1440, ScalePct: 100}}
	got := appendFyRunWindowEnv([]string{"REIMS_VGPU_WINDOW_BORDERLESS=0"}, dir, displays, true, "5120x2880", false)
	if !slices.Contains(got, "REIMS_VGPU_WINDOW_BORDERLESS=0") || slices.Contains(got, "REIMS_VGPU_WINDOW_BORDERLESS=1") {
		t.Fatalf("explicit borderless override not preserved: %v", got)
	}
	if !slices.Contains(got, "REIMS_VGPU_WINDOW_FIXED_MODE=1") {
		t.Fatalf("expected fixed mode env for 5K on 2560x1440 display: %v", got)
	}
	if !slices.Contains(got, vmstart.WindowAspectLockEnv+"=1") {
		t.Fatalf("expected aspect lock env: %v", got)
	}
	headless := appendFyRunWindowEnv(nil, dir, displays, true, "5120x2880", true)
	if len(headless) != 0 {
		t.Fatalf("expected no window env in headless mode, got %v", headless)
	}
}
