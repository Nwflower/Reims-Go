package macosdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/pelletier/go-toml/v2"
)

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
			if err != nil || got != want {
				t.Fatalf("help %q override %t: got %t, %v", tc.help, override, got, err)
			}
		}
	}

	c.Env = append(slices.Clone(env), "CLICOLOR_FORCE=1", "REIMS_TEST_CTL_START_HELP=Options:\n  --incoming\n  --extra-args <ARGS>")
	envSnapshot := slices.Clone(c.Env)
	if got, err := c.SupportsIncoming(t.Context(), true); err != nil || !got {
		t.Fatalf("NO_COLOR probe under CLICOLOR_FORCE=1: got %t, %v", got, err)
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
		{name: "failed load incoming peer", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "inmigrate"},
		{name: "failed load running peer", help: "--incoming", flags: []string{"--incoming"}, qmpStatus: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
			cfg := d.getConfig()
			t.Chdir(cfg.DataRoot)
			cfg.DataRoot = "." // Keep the AF_UNIX address short on Windows.
			d.getConfig = func() config.Config { return cfg }
			original := sealIncomingFixture(t, d, dir, tc.args)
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
			socket := qmp.SocketPathForVM(dir, "normal-vm", cfg.TempDir())
			var peers, quits atomic.Int32
			serveRejectedLoad(t, socket, tc.qmpStatus, &peers, &quits)
			req := driver.ResumeRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			_, err = d.resumeWithHost(t.Context(), req, coldDisplayHost)
			if err == nil || !reims.HasSuspendState(dir) {
				t.Fatalf("failed resume should keep snapshot: %v", err)
			}
			if tc.failHelp && !strings.Contains(err.Error(), "fixture refused help") ||
				tc.changeMedia && !strings.Contains(err.Error(), "attached media changed") ||
				tc.qmpStatus != "" && !strings.Contains(err.Error(), "fixture refused media") {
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
			if tc.qmpStatus == "" && peers.Load() != 0 || tc.qmpStatus != "" && peers.Load() != 2 ||
				(quits.Load() == 1) != (tc.qmpStatus == "inmigrate") {
				t.Fatalf("status %q, QMP peers %d, quits %d", tc.qmpStatus, peers.Load(), quits.Load())
			}
			after, err := os.Stat(path)
			if err != nil || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("configuration timestamp changed: %v", err)
			}
			if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, original) {
				t.Fatalf("configuration bytes changed: %q, %v", raw, err)
			}
		})
	}
}

func serveRejectedLoad(t *testing.T, socket, status string, peers, quits *atomic.Int32) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			peers.Add(1)
			io.WriteString(conn, "{\"QMP\":{}}\n")
			dec := json.NewDecoder(conn)
			for {
				var req struct{ Execute string }
				if err := dec.Decode(&req); err != nil {
					break
				}
				switch req.Execute {
				case "qmp_capabilities":
					fmt.Fprintln(conn, `{"return":{}}`)
				case "query-status":
					fmt.Fprintf(conn, "{\"return\":{\"status\":%q,\"running\":%t}}\n", status, status == "running")
				case "quit":
					quits.Add(1)
					fmt.Fprintln(conn, `{"return":{}}`)
				default:
					fmt.Fprintln(conn, `{"error":{"class":"GenericError","desc":"fixture refused media"}}`)
				}
			}
			conn.Close()
		}
	}()
}

func TestResumeIncomingLegacyFallback(t *testing.T) {
	for _, help := range []string{"--headless", "--incoming"} {
		t.Run(help, func(t *testing.T) {
			d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
			args := []string{"-no-reboot", "-qmp", managedReboot}
			sealIncomingFixture(t, d, dir, args)
			t.Setenv("REIMS_TEST_CTL_START_HELP", help)
			t.Setenv("REIMS_TEST_CTL_FAIL_START", "1")
			req := driver.ResumeRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
			_, err := d.resumeWithHost(t.Context(), req, coldDisplayHost)
			if err == nil || !reims.HasSuspendState(dir) {
				t.Fatalf("failed legacy resume: %v", err)
			}
			want := "set normal-vm --extra-args -incoming defer\nstart normal-vm fixed=1\n" +
				"set normal-vm --extra-args " + reims.JoinShellArgs(args) + "\nstop --force normal-vm\n"
			if got := commands(); got != want {
				t.Fatalf("commands %q, want %q", got, want)
			}
		})
	}
}
