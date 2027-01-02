//go:build windows && amd64

package macosdriver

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

	"github.com/Microsoft/go-winio"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Run a copy of this test executable as the selected runtime. No legacy
// executable is installed. Only the child's named pipe is mocked.
func init() {
	if filepath.Base(os.Args[0]) == "fyrun.exe" && os.Getenv("REIMS_TEST_FYRUN_DRIVER") == "1" {
		if err := runDriverFixture(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func runDriverFixture(args []string) error {
	if len(args) < 2 {
		return errors.New("missing command")
	}
	if args[0] == "probe" && args[1] == "suspend" {
		if len(args) != 4 || args[2] != "--gpu-dylib" || filepath.Base(args[3]) != "reims_vgpu_c.dll" {
			return fmt.Errorf("unexpected probe %v", args)
		}
		fmt.Println(`{"supported":true}`)
		return nil
	}
	if args[0] == "img" {
		switch args[1] {
		case "info":
			if _, err := os.Stat(args[3] + ".grown"); err == nil {
				fmt.Println(`{"format":"qcow2","virtual_size":8589934592,"file_size":512}`)
			} else {
				fmt.Println(`{"format":"qcow2","virtual_size":4294967296,"file_size":512}`)
			}
		case "check":
			fmt.Println(`{"valid":true}`)
		case "convert":
			data, err := os.ReadFile(args[len(args)-2])
			if err != nil {
				return err
			}
			return os.WriteFile(args[len(args)-1], encodeSimpleQCOW2(data), 0600)
		case "resize":
			return os.WriteFile(args[2]+".grown", []byte(args[3]), 0600)
		case "compact":
			return nil
		case "snapshot":
			if args[2] == "list" {
				fmt.Println(`[{"id":"1","name":"clean","date_sec":42}]`)
			} else if args[2] != "apply" {
				return fmt.Errorf("unexpected snapshot operation %s", args[2])
			}
		default:
			return fmt.Errorf("unexpected img command %v", args)
		}
		return nil
	}
	if args[0] != "run" {
		return fmt.Errorf("unexpected command %v", args)
	}
	if args[1] == "--help" {
		fmt.Println("--apple-profile --firmware-code --firmware-vars --nvme --nvme-opencore --backing-root --xhci --gpu-dylib --gpu-rom --display --pool-mib --cpus --memory-mib --control --serial-log --quiet-serial --window --window-title --net-mode --net-mac --port-forward --virtio-sound --load-state")
		return nil
	}
	if os.Getenv("REIMS_TEST_CLOSE_ENV") == "1" {
		if os.Getenv("REIMS_GO_VM_CLOSE_EXE") == "" || os.Getenv("REIMS_GO_VM_CLOSE_NAME") != driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "mac").Key() {
			return errors.New("missing desktop close callback")
		}
	}
	i := slices.Index(args, "--control")
	if i < 0 {
		return errors.New("no control endpoint")
	}
	if j := slices.Index(args, "--load-state"); j >= 0 {
		if raw, err := os.ReadFile(args[j+1]); err != nil || string(raw) != "snap" {
			return errors.New("wrong snapshot")
		}
		if err := os.WriteFile("restored", []byte(args[j+1]), 0600); err != nil {
			return err
		}
	}
	listener, err := winio.ListenPipe(strings.TrimPrefix(args[i+1], "pipe:"), nil)
	if err != nil {
		return err
	}
	defer listener.Close()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		var req struct {
			Method string
			Params struct{ Path, Mode string }
		}
		err = json.NewDecoder(conn).Decode(&req)
		if err != nil {
			conn.Close()
			return err
		}
		switch req.Method {
		case "hello":
			if _, e := os.Stat("blocked"); e == nil {
				_, err = fmt.Fprintln(conn, `{"id":1,"result":{"persistent_suspend":{"supported":false,"reason":"device lost"}}}`)
			} else {
				_, err = fmt.Fprintln(conn, `{"id":1,"result":{"persistent_suspend":{"supported":true}}}`)
			}
			conn.Close()
			if err != nil {
				return err
			}
			continue
		case "ping":
			state, ok := (fyrun.Manager{}).InspectRunning(".")
			if !ok || state.PID != os.Getpid() || state.CreatedAt <= 0 {
				conn.Close()
				return errors.New("state not published before ping")
			}
		case "reboot":
			conn.Close()
			os.Exit(fyrun.ExitCodeReboot)
		case "shutdown":
			if _, e := os.Stat("ignore-acpi"); e == nil && req.Params.Mode == "acpi" {
				_ = os.WriteFile("waiting", nil, 0600)
				req.Method = "ignored"
			}
		case "vm_pause":
		case "vm.snapshot.save":
			if err := os.WriteFile(req.Params.Path, []byte("snap"), 0600); err != nil {
				conn.Close()
				return err
			}
		default:
			conn.Close()
			return fmt.Errorf("unexpected method %s", req.Method)
		}
		_, err = fmt.Fprintln(conn, `{"id":1,"result":{"bytes":4}}`)
		conn.Close()
		if err != nil || req.Method == "shutdown" {
			return err
		}
	}
}

func installDriverFixture(t *testing.T, d *ReimsMacOSDriver) string {
	t.Helper()
	t.Setenv("REIMS_TEST_FYRUN_DRIVER", "1")
	cfg := d.getConfig()
	dir := filepath.Join(cfg.RuntimesDir(), rt.FyRunKind, "abc1234")
	manifest, _ := json.Marshal(rt.Manifest{SchemaVersion: 2, Kind: rt.FyRunKind, Commit: "abc1234", RuntimeAPI: rt.FyRunRuntimeAPI, Platform: rt.HostRuntimePlatform(), Capabilities: []string{rt.FyRunMacOSCapability}})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for rel, raw := range map[string][]byte{"manifest.json": manifest, "bin/fyrun.exe": exe, "bin/reims_vgpu_c.dll": []byte("dll"), "share/ReimsGraphics.rom": []byte("rom")} {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0700); err != nil {
			t.Fatal(err)
		}
	}
	graphics.Write(t, dir, "v1")
	if _, err := d.fyRuntime(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFyRunOfflineSuspendProbe(t *testing.T) {
	d, _ := newFyDriver(t)
	installDriverFixture(t, d)
	active, err := d.fyRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if d.suspendProbe.supported(active, "", nil) {
		t.Fatal("unconfirmed support")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !d.suspendProbe.supported(active, "", nil) {
		if time.Now().After(deadline) {
			t.Fatal("probe did not return supported")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFyRunDiskCommands(t *testing.T) {
	d, dir := newFyDriver(t)
	root := installDriverFixture(t, d)
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(dir, "disk.qcow2"), make([]byte, 512), 0600); err != nil {
		t.Fatal(err)
	}
	snaps, err := d.ListSnapshots(ctx, "mac")
	if err != nil || len(snaps) != 1 || snaps[0].Name != "clean" {
		t.Fatalf("snapshots %v: %v", snaps, err)
	}
	if err = d.RunSnapshot(ctx, "mac", "restore", "clean", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = d.ResizeDisk(ctx, "mac", "1G", nil, nil); err == nil {
		t.Fatal("accepted shrink")
	}
	res, err := d.ResizeDisk(ctx, "mac", "+4G", nil, nil)
	if err != nil || res.NewVirtualBytes != 8<<30 {
		t.Fatalf("resize %+v: %v", res, err)
	}
	if _, err = d.CompactDisk(ctx, "mac", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(root, "share", "ReimsGraphics.rom")); err != nil {
		t.Fatal(err)
	}
	if _, err = d.ListSnapshots(ctx, "mac"); err == nil {
		t.Fatal("accepted runtime missing graphics ROM")
	}
}

func TestFyRunDriverProcessSuspendResume(t *testing.T) {
	t.Setenv("REIMS_TEST_CLOSE_ENV", "1")
	testFyRunProcess(t, false)
}
func TestExternalForceDuringShutdown(t *testing.T) { testFyRunProcess(t, true) }
func testFyRunProcess(t *testing.T, external bool) {
	d, dir := newFyDriver(t)
	installDriverFixture(t, d)
	d.opts.ManagedByDesktop = !external
	assets := prepareMigrateTestAssets(t)
	writeTestOpenCoreQCOW2(t, filepath.Join(dir, "opencore.qcow2"), opencore.BuildOptions{OpenCoreDir: assets.ocDir, LiluKextPath: assets.liluDir, VirtualSMCKextPath: assets.vsmcDir})
	for _, file := range []string{"disk.qcow2", "OVMF_CODE.fd", "OVMF_VARS.fd"} {
		if err := os.WriteFile(filepath.Join(dir, file), make([]byte, 512), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	ref := driver.NewVMRef(d.ID(), "mac")
	inspect := func(string) host.Report { return host.Report{WHPX: host.WHPXReady} }
	if _, err := d.startWithHost(ctx, driver.StartRequest{Ref: ref}, inspect); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Stop(ctx, "mac", true, nil, nil) }()
	if err := d.Delete(ctx, "mac", false, nil, nil); !errors.Is(err, startprep.ErrFyRunRunning) {
		t.Fatalf("delete: %v", err)
	}
	old, ok := (fyrun.Manager{}).InspectRunning(dir)
	if !ok {
		t.Fatal("missing running state")
	}
	if external {
		if err := os.WriteFile(filepath.Join(dir, "ignore-acpi"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		wait, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- d.Stop(wait, "mac", false, nil, nil) }()
		for {
			if _, e := os.Stat(filepath.Join(dir, "waiting")); e == nil {
				break
			}
			if wait.Err() != nil {
				t.Fatal(wait.Err())
			}
			time.Sleep(10 * time.Millisecond)
		}
		other := NewReimsMacOSDriver(d.getConfig)
		force, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		if err := other.Stop(force, "mac", true, nil, nil); err != nil {
			t.Errorf("external force blocked: %v", err)
		}
		if err := <-done; !errors.Is(err, driver.ErrStopSuperseded) {
			t.Errorf("missing supersession for restart: %v", err)
		}
		return
	}
	conn, err := winio.DialPipeContext(ctx, old.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintln(conn, `{"id":1,"method":"reboot"}`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("no supervised relaunch after exit code 10")
		}
		next, live := (fyrun.Manager{}).InspectRunning(dir)
		if live && next.PID != old.PID && next.CreatedAt != 0 {
			// Wait until the new instance is fully ready, not just published.
			if _, release, err := d.lockFyVM(ctx, "mac", false); err == nil {
				release()
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Suspend(ctx, driver.SuspendRequest{Ref: ref}); err == nil || strings.Contains(err.Error(), "device lost") || strings.Contains(err.Error(), "suspendGPUUnavailable") || !strings.Contains(err.Error(), "E_FYRUN_SUSPEND_UNSUPPORTED") {
		t.Fatalf("missing localized suspend rejection: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	result, err := d.Suspend(ctx, driver.SuspendRequest{Ref: ref})
	if err != nil || result.VMStateSize != 4 {
		t.Fatalf("suspend %+v %v", result, err)
	}
	info, err := d.Show(ctx, ref.Name)
	if err != nil || info.State != "suspended" || !slices.Contains(info.Capabilities, driver.CapResume) || slices.Contains(info.Capabilities, driver.CapSuspend) {
		t.Fatalf("saved state hidden or mismatched: %v %v", info.Capabilities, err)
	}
	if _, err = d.resumeWithHost(ctx, driver.ResumeRequest{Ref: ref}, inspect); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "restored")); err != nil || string(raw) != filepath.Join(dir, "fyrun.vmstate") {
		t.Fatalf("restored %q: %v", raw, err)
	}
	if err = d.Stop(ctx, "mac", false, nil, nil); err != nil {
		t.Fatal(err)
	}

	if state, err := (fyrun.Manager{}).InspectSuspendState(dir); err != nil || state != nil {
		t.Fatalf("stale snapshot %v: %v", state, err)
	}
}
