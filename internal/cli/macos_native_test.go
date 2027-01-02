package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

func TestMain(m *testing.M) {
	// The provision test runs this binary as reims-ctl.
	if dir := os.Getenv("REIMS_TEST_PROVISION_DIR"); dir != "" {
		switch {
		case slices.Equal(os.Args[1:], []string{"show", "mac"}):
			extra := reims.MergeProvisionArgs("-no-reboot", installer.ProvisionImagePath(dir))
			fmt.Printf("Directory  %s\nState  stopped\nExtra args  %s\n", dir, extra)
			os.Exit(0)
		case slices.Equal(os.Args[1:], []string{"set", "--help"}):
			os.Exit(0)
		case slices.Equal(os.Args[1:], []string{"set", "mac", "--extra-args", "-no-reboot"}):
			if _, err := os.Stat(installer.ProvisionImagePath(dir)); os.IsNotExist(err) {
				os.Exit(42)
			}
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func TestVMProvisionClearSetFailure(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	runtimeDir := filepath.Join(cfg.RuntimesDir(), "test")
	ctl := rt.Installed{Dir: runtimeDir}.ControlPath()
	if err := os.MkdirAll(filepath.Dir(ctl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "manifest.json"), []byte(`{"commit":"test"}`), 0o644); err != nil {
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
	if err := os.WriteFile(ctl, exe, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("REIMS_TEST_PROVISION_DIR", dir)
	img := installer.ProvisionImagePath(dir)
	if err := os.WriteFile(img, []byte("provision"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdVMMacOSProvision(t.Context(), cfg, cfg.Locale, []string{"mac", "--clear"})
	})
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("clear with failed set: err=%v, stdout=%q", err, out)
	}
	if !strings.Contains(err.Error(), "REIMSPROV") || !strings.Contains(err.Error(), "mac") || strings.Contains(out, "Securely wiped") {
		t.Fatalf("unexpected clear result: err=%v, stdout=%q", err, out)
	}
}

func TestCLICreateRespectsGUILockBeforeTargetExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "custom-mac")
	release, err := filelock.Acquire(t.Context(), dir+".reims-go-create.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	release()
	if !errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("CLI create with occupied target = %v", err)
	}
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); !errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("second CLI create = %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("lock changed target: %v", err)
	}
}

func TestCLICreateUsesSameDefaultLockAsGUI(t *testing.T) {
	root := t.TempDir()
	dir := reims.ResolveCreateTargetDir(root, reims.CreateOpts{Name: "new-mac"})
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	gui, err := os.OpenFile(filepath.Join(root, "reims-ctl", "vms.create-locks", "new-mac.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gui.Close()
	if ok, err := filelock.TryLock(gui); err != nil || ok {
		t.Fatalf("GUI lock acquired during CLI creation: %v, %v", ok, err)
	}
}

func TestCLICreateProtectsNonemptyTarget(t *testing.T) {
	for _, name := range []string{".reims-ctl-creating", "vm.toml", "user-data"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); err == nil {
				t.Fatal("accepted nonempty target")
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "keep" {
				t.Fatalf("file changed: %q, %v", raw, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
			if err != nil {
				t.Fatalf("failed check leaked lock: %v", err)
			}
			defer lock.Close()
		})
	}
}

func TestCLICreateRecordsReleaseExceptForDiskImports(t *testing.T) {
	for _, tc := range []struct{ mode, disk, want string }{
		{"", "", "tahoe"}, {"apple", "", "tahoe"}, {"disk", "existing.img", ""}, {"", "existing.img", ""},
	} {
		target := t.TempDir()
		opts := reims.CreateOpts{MacOS: " tahoe ", SourceMode: tc.mode, Disk: tc.disk}
		creation := macOSCreation(target, opts, false, func(line string) { t.Error(line) })
		dir, err := creation.Record("")
		if err != nil || dir != target || reims.ReadReleaseRecord(dir) != tc.want {
			t.Fatalf("mode=%q disk=%q, dir=%q release=%q err=%v", tc.mode, tc.disk, dir, reims.ReadReleaseRecord(dir), err)
		}
	}
}

func TestNewMacOSConsoleManagerDispatchesFyRunEndpoint(t *testing.T) {
	vmDir := socketdir.NewAbsolute(t)
	endpoint := fyrun.ControlEndpoint(vmDir)
	ln, err := listenTestFyRunControl(endpoint)
	if err != nil {
		t.Fatalf("listen FyRun endpoint %s: %v", endpoint, err)
	}
	defer ln.Close()

	type keyEvent struct {
		Method  string `json:"method"`
		Code    uint16
		Pressed bool
	}
	var (
		mu     sync.Mutex
		events []keyEvent
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, rerr := bufio.NewReader(conn).ReadBytes('\n')
			if rerr == nil {
				var req struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
					Params struct {
						Code    uint16 `json:"code"`
						Pressed bool   `json:"pressed"`
					} `json:"params"`
				}
				if json.Unmarshal(line, &req) == nil {
					mu.Lock()
					events = append(events, keyEvent{Method: req.Method, Code: req.Params.Code, Pressed: req.Params.Pressed})
					mu.Unlock()
					fmt.Fprintf(conn, "{\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
				}
			}
			_ = conn.Close()
		}
	}()

	mgr := newMacOSConsoleManager(func(context.Context, string) string {
		return "fyrun://" + endpoint
	})
	defer mgr.Close()

	n, err := mgr.TypeText(t.Context(), vmDir, "a", nil)
	_ = ln.Close()
	<-done
	if err != nil {
		t.Fatalf("TypeText via FyRun endpoint failed: %v", err)
	}
	if n != 1 {
		t.Fatalf("TypeText typed %d strokes, want 1", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("received %d FyRun RPCs (%+v), want 2 (down + up)", len(events), events)
	}
	if events[0] != (keyEvent{Method: "input.key", Code: 4, Pressed: true}) ||
		events[1] != (keyEvent{Method: "input.key", Code: 4, Pressed: false}) {
		t.Fatalf("unexpected FyRun key RPC sequence: %+v", events)
	}
}

func TestResolveMacOSConsoleEndpointAndRegisteredVMDir(t *testing.T) {
	dataRoot := t.TempDir()
	vmDir := filepath.Join(t.TempDir(), "tahoe")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	store := registry.Store{Dir: registry.Dir(dataRoot)}
	if err := store.RegisterVM(t.Context(), "tahoe", vmDir); err != nil {
		t.Fatal(err)
	}

	gotDir, err := resolveRegisteredMacOSVMDir(dataRoot, "tahoe")
	if err != nil || !strings.EqualFold(filepath.Clean(gotDir), filepath.Clean(vmDir)) {
		t.Fatalf("resolveRegisteredMacOSVMDir = (%q, %v), want %q", gotDir, err, vmDir)
	}
	if _, err := resolveRegisteredMacOSVMDir(dataRoot, "missing-vm"); err == nil {
		t.Fatal("expected error for unregistered VM")
	}

	fallbackQMP := filepath.Join(vmDir, "qmp.sock")
	if got := resolveMacOSConsoleEndpoint(vmDir, fallbackQMP); got != fallbackQMP {
		t.Fatalf("stopped VM endpoint = %q, want fallback QMP %q", got, fallbackQMP)
	}

	createdAt, _ := host.ProcessCreateTime(uint32(os.Getpid()))
	wantEP := fyrun.ControlEndpoint(vmDir)
	stateRaw, err := json.Marshal(fyrun.RuntimeState{
		PID:       os.Getpid(),
		CreatedAt: createdAt,
		Endpoint:  wantEP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "fyrun.state.json"), stateRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolveMacOSConsoleEndpoint(vmDir, fallbackQMP); got != "fyrun://"+wantEP {
		t.Fatalf("live FyRun endpoint = %q, want %q", got, "fyrun://"+wantEP)
	}
}
