package macosdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/pelletier/go-toml/v2"
)

func TestLegacyJournalDoesNotBlockInspection(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	cfg := d.getConfig()
	registry := filepath.Join(cfg.XDGConfigDir(), "reims-ctl")
	t.Setenv("REIMS_CTL_CONFIG_DIR", registry)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := filepath.Join(cfg.DataRoot, "vms", "installer-vm")
	if err := os.MkdirAll(registry, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, "vms.toml"), []byte(fmt.Sprintf("[[vm]]\nname='installer-vm'\ndir='%s'\n", dir)), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := d.client()
	if err != nil {
		t.Fatal(err)
	}
	inspect := func() {
		t.Helper()
		if list, err := c.List(t.Context()); err != nil || len(list) != 3 {
			t.Fatalf("list: %d VMs, %v", len(list), err)
		}
		if list, err := c.ListRaw(t.Context()); err != nil || len(list) != 3 {
			t.Fatalf("raw list: %d VMs, %v", len(list), err)
		}
		if detail, err := c.Show(t.Context(), "installer-vm"); err != nil || detail.Directory != dir {
			t.Fatalf("show: %q, %v", detail.Directory, err)
		}
	}
	func() {
		release, err := reims.LockVMOperation(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := os.WriteFile(filepath.Join(dir, ".reims-go-resume.json"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		inspect()
	}()
	inspect()
	if runtime.GOOS == "windows" {
		var syntax *json.SyntaxError
		if release, err := reims.LockVMOperation(dir); err == nil {
			release()
			t.Fatal("a corrupt restore journal allowed a VM operation")
		} else if !errors.As(err, &syntax) {
			t.Fatalf("expected the journal error, got %v", err)
		}
	}
}

func TestSupportsIncomingProbe(t *testing.T) {
	d, _, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
	t.Setenv("REIMS_CTL_INSPECT_ONLY", "0")
	c, _, err := d.startClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListRaw(t.Context()); err != nil {
		t.Fatal(err)
	}
	env := slices.Clone(c.Env)
	for _, tc := range []struct {
		help            string
		plain, override bool
	}{
		{"Options:\n    --incoming\n  -a, --extra-args=<ARGS>   Override", true, true},
		{"  -i,--incoming   Wait for restore", true, false},
		{" --incoming-file <FILE>\n --extra-args <ARGS>", false, false},
		{" --incoming\n --extra-args-file <FILE>", true, false},
		{" --headless    See --incoming and --extra-args\nSee --incoming for details.", false, false},
		{"Options:\n      --headless\n          --incoming is available in a later release\n  -h, --help\n\nExamples:\n  --incoming", false, false},
		{"Options:\n  -h, --help", false, false},

		{"  --headless    Open without a window\n                --incoming is unavailable here", false, false},
		{"  --headless    Open without a window\n                --extra-args is unavailable here", false, false},
		{"  --headless\n\nExamples:\n  --incoming", false, false},
		{"  --headless\n\nExamples:\n  --extra-args", false, false},
		{"Usage: reims-ctl start [OPTIONS] <NAME>\n\n  --incoming\n  --extra-args <ARGS>", true, true},

		{"Options:\n  -i,--incoming\n      --extra-args <ARGS>", true, true},
		{"Options:\n  -v    Verbose output\n        --incoming is unsupported here", false, false},
		{"  --headless\n\n  Examples:\n  --incoming", false, false},
		{"  -v  Verbose text\n      --incoming is unavailable here", false, false},
		{"  --incoming\n\n  Examples:\n  --extra-args=-no-reboot", true, false},

		{"\x1b[1;4mOptions:\x1b[0m\n  \x1b[1m--incoming\x1b[0m\n  \x1b[1m--extra-args\x1b[0m <ARGS>", true, true},
		{"\x1b[1;4mOptions:\x1b[0m\n  \x1b[1m--headless\x1b[0m\n      \x1b[2m--incoming is not supported\x1b[0m", false, false},
	} {
		c.Env = append(slices.Clone(env), "REIMS_TEST_CTL_START_HELP="+tc.help)
		for _, override := range []bool{false, true} {
			got, err := c.SupportsIncoming(t.Context(), override)
			want := tc.plain
			if override {
				want = tc.override
			}
			if err != nil || got.OneShot != want {
				t.Fatalf("help %q override %t: got %+v, %v", tc.help, override, got, err)
			}
		}
	}

	c.Env = append(slices.Clone(env), "CLICOLOR_FORCE=1", "REIMS_TEST_CTL_START_HELP=Options:\n  --incoming\n  --extra-args <ARGS>")
	envSnapshot := slices.Clone(c.Env)
	if got, err := c.SupportsIncoming(t.Context(), true); err != nil || !got.OneShot {
		t.Fatalf("NO_COLOR probe under CLICOLOR_FORCE=1: got %+v, %v", got, err)
	}
	if !slices.Equal(c.Env, envSnapshot) {
		t.Fatalf("SupportsIncoming mutated c.Env")
	}
	c.Env = append(env, "REIMS_TEST_CTL_SLOW_HELP=1")
	parent, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if _, err := c.SupportsIncoming(parent, false); !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 2*time.Second {
		t.Fatalf("parent deadline: %v after %v", err, time.Since(begin))
	}
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if _, err := c.SupportsIncoming(canceled, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe: %v", err)
	}
	begin = time.Now()
	if _, err := c.SupportsIncoming(t.Context(), false); !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 5*time.Second {
		t.Fatalf("probe deadline: %v after %v", err, time.Since(begin))
	}
	c.Binary = filepath.Join(t.TempDir(), "missing-ctl")
	if _, err := c.SupportsIncoming(t.Context(), false); err == nil {
		t.Fatal("missing binary accepted")
	}
	if got := commands(); got != "" {
		t.Fatalf("probe launched VM: %q", got)
	}
}

func sealIncomingFixture(t *testing.T, d *ReimsMacOSDriver, dir string, args []string) []byte {
	t.Helper()
	path := filepath.Join(dir, "vm.toml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := toml.Marshal(map[string][]string{"extra_args": args})
	if err != nil {
		t.Fatal(err)
	}
	original = slices.Concat([]byte("# unknown fields and formatting survive resume\r\n"), encoded, original,
		[]byte("[future]\r\nextra_args = ['keep'] # nested\r\n"))
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_VM_CONFIG", path)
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
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reims.SealSuspend(detail, active, []string{disk}); err != nil {
		t.Fatal(err)
	}
	return original
}

// The fixture reports WHPX ready on every host. Only Windows can put the
// launcher in a job and authenticate its QEMU process.
func assertUnsupportedIncoming(t *testing.T, dir string, commands func() string, err error) {
	t.Helper()
	if !errors.Is(err, errors.ErrUnsupported) || !reims.HasSuspendState(dir) || commands() != "" {
		t.Fatalf("unsupported resume = %v, snapshot present = %t, commands = %q", err, reims.HasSuspendState(dir), commands())
	}
}

const managedReboot = "unix:/tmp/qmp-reboot.sock,server=on,wait=off"

func TestResumeIncomingModernPath(t *testing.T) {
	user := []string{"-drive", "file=/a b/it's mine.img", "-qmp", "unix:/user.sock"}
	reboot := []string{"-no-reboot", "-qmp", managedReboot}
	for _, tc := range []struct {
		name, help                       string
		args, flags                      []string
		failHelp, changeMedia, failStart bool
		qmpStatus                        string
	}{
		{name: "incoming alone", help: "--incoming", args: user, flags: []string{"--incoming"}, failStart: true},
		{name: "strip desktop args", help: "--incoming\n--extra-args <ARGS>", args: slices.Concat(user, reboot), flags: []string{"--incoming", "--extra-args=" + reims.JoinShellArgs(user)}, failStart: true},
		{name: "empty override", help: "--incoming\n--extra-args=<ARGS>", args: reboot, flags: []string{"--incoming", "--extra-args="}, failStart: true},
		{name: "failed probe", failHelp: true},
		{name: "media changed", help: "--incoming", changeMedia: true},
		{name: "legacy media changed", help: "--headless", changeMedia: true},
		{name: "keep user monitor", help: "--incoming\n--extra-args <ARGS>", args: []string{"-no-reboot", "-qmp", "unix:/data/qmp-user.sock,server=on,wait=off"}, flags: []string{"--incoming"}, failStart: true},
		{name: "ctl failed after creating QEMU", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "after-spawn"},
		{name: "same name without open disk", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "wrong-file"},
		{name: "different media", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "different-media"},
		{name: "failed load incoming peer", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "inmigrate"},
		{name: "failed load running peer", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
			cfg := d.getConfig()
			t.Chdir(cfg.DataRoot)
			cfg.DataRoot = "." // Keep the AF_UNIX address short on Windows.
			d.getConfig = func() config.Config { return cfg }
			args := slices.Clone(tc.args)
			for i, arg := range args {
				if arg == managedReboot {
					args[i] = "unix:" + filepath.ToSlash(qmp.RebootSocketPath(dir, cfg.TempDir(), "normal-vm")) + ",server=on,wait=off"
				}
			}
			original := sealIncomingFixture(t, d, dir, args)
			path := filepath.Join(dir, "vm.toml")
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("REIMS_TEST_CTL_START_HELP", tc.help)
			if tc.failHelp {
				t.Setenv("REIMS_TEST_CTL_FAIL_HELP", "1")
			}
			if tc.changeMedia {
				t.Setenv("REIMS_TEST_CHANGE_MEDIA_ON_HELP", filepath.Join(dir, "system.qcow2"))
			}
			if tc.failStart {
				t.Setenv("REIMS_TEST_CTL_FAIL_START", "1")
			}
			argvFile := filepath.Join(dir, "argv.json")
			t.Setenv("REIMS_TEST_START_ARGV", argvFile)
			serveIncoming(t, d, dir, tc.qmpStatus)
			req := driver.ResumeRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			_, err = d.resumeWithHost(t.Context(), req, coldDisplayHost)
			if err == nil || !reims.HasSuspendState(dir) {
				t.Fatalf("failed resume should keep snapshot: %v", err)
			}
			after, statErr := os.Stat(path)
			if statErr != nil || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("configuration timestamp changed: %v", statErr)
			}
			if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, original) {
				t.Fatalf("configuration bytes changed: %q, %v", raw, err)
			}
			if runtime.GOOS != "windows" && tc.flags != nil {
				assertUnsupportedIncoming(t, dir, commands, err)
				return
			}
			if tc.failHelp && !strings.Contains(err.Error(), "fixture refused help") ||
				tc.changeMedia && !strings.Contains(err.Error(), "attached media changed") ||
				tc.qmpStatus == "wrong-file" && !strings.Contains(err.Error(), "sealed file is not open") ||
				tc.qmpStatus == "different-media" && (!strings.Contains(err.Error(), "system.qcow2") || !strings.Contains(err.Error(), "tools.img")) ||
				tc.qmpStatus == "inmigrate" && !strings.Contains(err.Error(), "fixture refused media") ||
				tc.qmpStatus == "running" && !strings.Contains(err.Error(), "expected an incoming QEMU") {
				t.Fatalf("unexpected resume error: %v", err)
			}
			if tc.flags == nil {
				if commands() != "" {
					t.Fatalf("commands before launch: %q", commands())
				}
			} else {
				got, err := os.ReadFile(argvFile)
				var argv []string
				if err != nil || json.Unmarshal(got, &argv) != nil || !slices.Equal(argv, append([]string{"start", "normal-vm"}, tc.flags...)) {
					t.Fatalf("start argv %s, %v; expected flags %q", got, err, tc.flags)
				}
				if got := commands(); strings.Count(got, "\n") != 1 {
					t.Fatalf("unexpected extra commands: %q", got)
				}
			}
			switch tc.qmpStatus {
			case "after-spawn":
				data, err := os.ReadFile(filepath.Join(dir, "qemu.pid"))
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				wait, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if err := host.WaitProcessExit(wait, uint32(pid), "qemu-system-x86_64.exe"); err != nil {
					t.Fatal(err)
				}
				checkIncomingCommands(t, dir, "")
			case "inmigrate", "wrong-file", "different-media":
				checkIncomingCommands(t, dir, "qmp_capabilities query-status query-block qmp_capabilities query-status quit")
			case "running":
				checkIncomingCommands(t, dir, "qmp_capabilities query-status qmp_capabilities query-status")
			default:
				if _, err := os.Stat(filepath.Join(dir, "qmp.log")); !os.IsNotExist(err) {
					t.Fatalf("unexpected QMP access: %v", err)
				}
			}
		})
	}
}

// Exercise the real launcher job, AF_UNIX peer credentials and open-file checks.
// The test process must not impersonate a QEMU started by the fake ctl.
func serveIncoming(t *testing.T, d *ReimsMacOSDriver, dir, scenario string) {
	t.Helper()
	if runtime.GOOS != "windows" || scenario == "" {
		return
	}
	cfg := d.getConfig()
	socket := qmp.SocketPathForVM(dir, "normal-vm", cfg.TempDir())
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_TEST_QMP_SOCKET", socket)
	t.Setenv("REIMS_TEST_QMP_SCENARIO", scenario)
	t.Setenv("REIMS_TEST_QEMU_DIR", dir)
	c, active, err := d.startClient()
	if err != nil {
		t.Fatal(err)
	}
	image := active.QemuPath()
	if err := os.MkdirAll(filepath.Dir(image), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(c.Binary, image); err != nil {
		t.Fatal(err)
	}
}

func startIncomingQEMU(args []string) int {
	dir := os.Getenv("REIMS_TEST_QEMU_DIR")
	cmd := exec.Command(os.Getenv("REIMS_CTL_QEMU"))
	cmd.Env = append(os.Environ(), "REIMS_TEST_QEMU_CHILD=1")
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer cmd.Process.Release()
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		raw, err := os.ReadFile(filepath.Join(dir, "qemu.pid"))
		if err == nil && string(raw) == strconv.Itoa(cmd.Process.Pid) {
			if os.Getenv("REIMS_TEST_QMP_SCENARIO") == "after-spawn" {
				return 1
			}
			if slices.Contains(args, "--incoming-json") {
				fmt.Fprintf(os.Stdout, `{"pid":%d,"socket":%q}`, cmd.Process.Pid, os.Getenv("REIMS_TEST_QMP_SOCKET"))
			}
			return 0
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 1
}

func runIncomingQEMU() int {
	time.AfterFunc(20*time.Second, func() { os.Exit(1) })
	dir, scenario := os.Getenv("REIMS_TEST_QEMU_DIR"), os.Getenv("REIMS_TEST_QMP_SCENARIO")
	socket := os.Getenv("REIMS_TEST_QMP_SOCKET")
	disk, err := os.Open(filepath.Join(dir, "system.qcow2"))
	if err != nil {
		return 1
	}
	defer disk.Close()
	if scenario == "wrong-file" {
		disk.Close()
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return 1
	}
	defer listener.Close()
	log, err := os.Create(filepath.Join(dir, "qmp.log"))
	if err != nil {
		return 1
	}
	defer log.Close()
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return 1
	}
	for peer := 1; ; peer++ {
		conn, err := listener.Accept()
		if err != nil {
			return 1
		}
		fmt.Fprintln(conn, `{"QMP":{}}`)
		dec := json.NewDecoder(conn)
		for {
			var req struct{ Execute string }
			if err := dec.Decode(&req); err != nil {
				break
			}
			fmt.Fprintln(log, req.Execute)
			switch req.Execute {
			case "query-status":
				if scenario == "running" {
					fmt.Fprintln(conn, `{"return":{"status":"running","running":true}}`)
				} else {
					fmt.Fprintln(conn, `{"return":{"status":"inmigrate","running":false}}`)
				}
			case "query-block":
				if scenario == "inmigrate" {
					fmt.Fprintln(conn, `{"error":{"class":"GenericError","desc":"fixture refused media"}}`)
				} else if scenario == "different-media" {
					fmt.Fprintln(conn, `{"return":[{"device":"reimstools","inserted":{"image":{"filename":"tools.img"}}}]}`)
				} else {
					fmt.Fprintln(conn, `{"return":[{"inserted":{"image":{"filename":"system.qcow2"}}}]}`)
				}
			case "query-migrate":
				fmt.Fprintln(conn, `{"return":{"status":"completed"}}`)
			default:
				fmt.Fprintln(conn, `{"return":{}}`)
			}
			if req.Execute == "cont" || req.Execute == "quit" || peer == 2 && scenario == "running" && req.Execute == "query-status" {
				conn.Close()
				return 0
			}
		}
		conn.Close()
	}
}

func checkIncomingCommands(t *testing.T, dir, expected string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "qmp.log"))
	if err != nil || strings.Join(strings.Fields(string(data)), " ") != expected {
		t.Fatalf("QMP commands = %s, %v, want %s", data, err, expected)
	}
}

func TestResumeIncomingLegacyFallback(t *testing.T) {
	for _, help := range []string{"--headless", "--incoming"} {
		t.Run(help, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
			cfg := d.getConfig()
			args := []string{"-no-reboot", "-qmp", "unix:" + filepath.ToSlash(qmp.RebootSocketPath(dir, cfg.TempDir(), "normal-vm")) + ",server=on,wait=off"}
			original := sealIncomingFixture(t, d, dir, args)
			t.Setenv("REIMS_TEST_CTL_START_HELP", help)
			t.Setenv("REIMS_TEST_CAPTURE_LEGACY", filepath.Join(dir, "during.toml"))
			t.Setenv("REIMS_TEST_CTL_FAIL_START", "1")
			req := driver.ResumeRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			_, err := d.resumeWithHost(t.Context(), req, coldDisplayHost)
			if err == nil || !reims.HasSuspendState(dir) {
				t.Fatalf("failed legacy resume: %v", err)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, "vm.toml")); err != nil || !bytes.Equal(original, raw) {
				t.Fatalf("legacy config was not restored: %q, %v", raw, err)
			}
			if runtime.GOOS != "windows" {
				assertUnsupportedIncoming(t, dir, commands, err)
				return
			}
			during, err := os.ReadFile(filepath.Join(dir, "during.toml"))
			var conf struct {
				Args []string `toml:"extra_args"`
			}
			if err != nil || toml.Unmarshal(during, &conf) != nil || !slices.Equal(conf.Args, []string{"-incoming", "defer"}) {
				t.Fatalf("legacy temporary arguments: %q, %v", during, err)
			}
			want := "start normal-vm fixed=1\n"
			if got := commands(); got != want {
				t.Fatalf("commands %q, want %q", got, want)
			}
		})
	}
}
