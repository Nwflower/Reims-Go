package vmmdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/drivertest"
)

type fakeVMMBehavior struct {
	sshHostPort   int
	ignoreACPI    bool
	exitCodeOnEnd int
	stringForward bool
}

type fakeVMMProcess struct {
	mu           sync.Mutex
	stdinR       *io.PipeReader
	stdinW       *io.PipeWriter
	stdoutR      *io.PipeReader
	stdoutW      *io.PipeWriter
	stderrR      *io.PipeReader
	stderrW      *io.PipeWriter
	pid          int
	exitCh       chan int
	doneOnce     sync.Once
	methodsSeen  []string
	serialWrites []string
	shutdowns    []string
	args         []string
	serialLog    string
}

func newFakeVMMProcess(pid int, args []string, b fakeVMMBehavior) *fakeVMMProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()

	serialLog := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--serial-log" {
			serialLog = args[i+1]
		}
	}

	p := &fakeVMMProcess{
		stdinR:    inR,
		stdinW:    inW,
		stdoutR:   outR,
		stdoutW:   outW,
		stderrR:   errR,
		stderrW:   errW,
		pid:       pid,
		exitCh:    make(chan int, 1),
		args:      append([]string(nil), args...),
		serialLog: serialLog,
	}
	go p.serve(b)
	return p
}

func (p *fakeVMMProcess) finish(code int) {
	p.doneOnce.Do(func() {
		p.exitCh <- code
		close(p.exitCh)
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinR.Close()
	})
}

func (p *fakeVMMProcess) serve(b fakeVMMBehavior) {
	if p.serialLog != "" {
		_ = os.WriteFile(p.serialLog, []byte("Linux version 6.12 (reims-vmm)\n"), 0o644)
	}
	_, _ = io.WriteString(p.stderrW, "reims-vmm: WHP partition initialized\n")

	hostPort := b.sshHostPort
	if hostPort == 0 {
		hostPort = 54321
	}
	var readyLine string
	if b.stringForward {
		readyLine = fmt.Sprintf(`{"event":"ready","protocol":1,"pid":%d,"forwards":["127.0.0.1:%d:22"]}`+"\n", p.pid, hostPort)
	} else {
		readyLine = fmt.Sprintf(`{"event":"ready","protocol":1,"pid":%d,"forwards":[{"host":"127.0.0.1","host_port":%d,"guest_port":22,"proto":"tcp"}]}`+"\n", p.pid, hostPort)
	}
	_, _ = io.WriteString(p.stdoutW, readyLine)

	sc := bufio.NewScanner(p.stdinR)
	for sc.Scan() {
		var req struct {
			ID     uint64         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		p.mu.Lock()
		p.methodsSeen = append(p.methodsSeen, req.Method)
		p.mu.Unlock()

		switch req.Method {
		case "hello":
			p.writeResp(req.ID, true, map[string]any{"protocol": 1, "version": "0.1.0-test"}, "")
		case "status":
			p.writeResp(req.ID, true, map[string]any{
				"state": "running",
				"pid":   p.pid,
				"cpus":  2,
				"forwards": []map[string]any{
					{"host": "127.0.0.1", "host_port": hostPort, "guest_port": 22, "proto": "tcp"},
				},
			}, "")
		case "forward.list":
			p.writeResp(req.ID, true, map[string]any{
				"forwards": []map[string]any{
					{"host": "127.0.0.1", "host_port": hostPort, "guest_port": 22, "proto": "tcp"},
				},
			}, "")
		case "serial.write":
			data, _ := req.Params["data"].(string)
			p.mu.Lock()
			p.serialWrites = append(p.serialWrites, data)
			p.mu.Unlock()
			if p.serialLog != "" {
				if f, err := os.OpenFile(p.serialLog, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
					_, _ = f.WriteString(data)
					_ = f.Close()
				}
			}
			p.writeResp(req.ID, true, map[string]any{"written": len(data)}, "")
		case "shutdown":
			mode, _ := req.Params["mode"].(string)
			p.mu.Lock()
			p.shutdowns = append(p.shutdowns, mode)
			p.mu.Unlock()
			p.writeResp(req.ID, true, map[string]any{"accepted": true}, "")
			if mode == "force" || (mode == "acpi" && !b.ignoreACPI) {
				p.finish(b.exitCodeOnEnd)
				return
			}
		default:
			p.writeResp(req.ID, false, nil, "unknown method: "+req.Method)
		}
	}
	p.finish(b.exitCodeOnEnd)
}

func (p *fakeVMMProcess) writeResp(id uint64, ok bool, result any, errMsg string) {
	env := map[string]any{"id": id, "ok": ok}
	if result != nil {
		env["result"] = result
	}
	if errMsg != "" {
		env["error"] = errMsg
	}
	raw, _ := json.Marshal(env)
	raw = append(raw, '\n')
	_, _ = p.stdoutW.Write(raw)
}

func (p *fakeVMMProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeVMMProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeVMMProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeVMMProcess) PID() int              { return p.pid }
func (p *fakeVMMProcess) Wait() (int, error) {
	code := <-p.exitCh
	if code == 0 {
		return 0, nil
	}
	return code, fmt.Errorf("exit status %d", code)
}
func (p *fakeVMMProcess) Kill() error {
	p.finish(1)
	return nil
}

type fakeLauncher struct {
	mu       sync.Mutex
	nextPID  int
	nextPort int
	behavior fakeVMMBehavior
	launched []*fakeVMMProcess
}

func newFakeLauncher(b fakeVMMBehavior) *fakeLauncher {
	return &fakeLauncher{nextPID: 9000, nextPort: 52000, behavior: b}
}

func (l *fakeLauncher) Launch(_ context.Context, _ string, args []string) (Process, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nextPID++
	l.nextPort++
	b := l.behavior
	if b.sshHostPort == 0 {
		b.sshHostPort = l.nextPort
	}
	p := newFakeVMMProcess(l.nextPID, args, b)
	l.launched = append(l.launched, p)
	return p, nil
}

func TestBuildBootArgs(t *testing.T) {
	cfg := VMConfig{
		Schema:    1,
		CPUs:      4,
		MemoryMiB: 2048,
		Boot: BootConfig{
			Kernel:  `C:\vm\vmlinuz`,
			Initrd:  `C:\vm\initrd.img`,
			Cmdline: "console=ttyS0 root=/dev/vda1 rw",
		},
		Disks: []DiskConfig{
			{Path: `C:\vm\root.raw`, ReadOnly: false},
			{Path: `C:\vm\seed.raw`, ReadOnly: true},
		},
		CloudInit: &CloudInitConfig{
			UserData: `C:\vm\user-data`,
			MetaData: `C:\vm\meta-data`,
		},
		Net: NetConfig{
			Enabled: true,
			SSHPort: 22,
		},
	}
	got := BuildBootArgs(cfg, `C:\vm\serial.log`)
	want := []string{
		"boot",
		"--kernel", `C:\vm\vmlinuz`,
		"--initrd", `C:\vm\initrd.img`,
		"--cmdline", "console=ttyS0 root=/dev/vda1 rw",
		"--cpus", "4",
		"--memory-mib", "2048",
		"--disk", `C:\vm\root.raw`,
		"--disk", `C:\vm\seed.raw,ro`,
		"--net",
		"--port-forward", "127.0.0.1:0:22",
		"--cloud-init-user-data", `C:\vm\user-data`,
		"--cloud-init-meta-data", `C:\vm\meta-data`,
		"--control", "stdio",
		"--serial-log", `C:\vm\serial.log`,
		"--non-interactive",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildBootArgs mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestControlClientProtocolV1RPCAndShutdownFallback(t *testing.T) {
	ctx := context.Background()

	t.Run("rpc_methods_and_acpi_poweroff", func(t *testing.T) {
		proc := newFakeVMMProcess(4242, nil, fakeVMMBehavior{sshHostPort: 53122, exitCodeOnEnd: ExitCodePoweroff})
		exitCh := make(chan ExitStatus, 1)
		client, ready, err := StartControlClient(ctx, proc, func(st ExitStatus) {
			exitCh <- st
		}, nil)
		if err != nil {
			t.Fatalf("StartControlClient: %v", err)
		}
		if ready.Protocol != 1 || ready.PID != 4242 || client.AssignedSSHPort(22) != 53122 {
			t.Fatalf("unexpected ready event: %+v, assignedPort=%d", ready, client.AssignedSSHPort(22))
		}
		hello, err := client.Hello(ctx)
		if err != nil || hello["version"] != "0.1.0-test" {
			t.Fatalf("Hello = %+v, err=%v", hello, err)
		}
		st, err := client.Status(ctx)
		if err != nil || st.State != "running" || st.PID != 4242 {
			t.Fatalf("Status = %+v, err=%v", st, err)
		}
		if err := client.SerialWrite(ctx, "uname -a\n"); err != nil {
			t.Fatalf("SerialWrite: %v", err)
		}
		fws, err := client.ForwardList(ctx)
		if err != nil || len(fws) != 1 || fws[0].HostPort != 53122 {
			t.Fatalf("ForwardList = %+v, err=%v", fws, err)
		}
		if err := client.ShutdownGraceful(ctx, 2*time.Second, time.Second); err != nil {
			t.Fatalf("ShutdownGraceful: %v", err)
		}
		exitStat := <-exitCh
		if exitStat.Code != 0 || exitStat.Reason != "poweroff" {
			t.Fatalf("exitStat = %+v, want poweroff (0)", exitStat)
		}
	})

	t.Run("acpi_ignored_falls_back_to_force", func(t *testing.T) {
		proc := newFakeVMMProcess(4243, nil, fakeVMMBehavior{
			sshHostPort:   53123,
			ignoreACPI:    true,
			stringForward: true,
		})
		client, _, err := StartControlClient(ctx, proc, nil, nil)
		if err != nil {
			t.Fatalf("StartControlClient: %v", err)
		}
		if got := client.AssignedSSHPort(22); got != 53123 {
			t.Fatalf("string forward AssignedSSHPort(22) = %d, want 53123", got)
		}
		if err := client.ShutdownGraceful(ctx, 40*time.Millisecond, time.Second); err != nil {
			t.Fatalf("ShutdownGraceful fallback: %v", err)
		}
		proc.mu.Lock()
		gotShutdowns := append([]string(nil), proc.shutdowns...)
		proc.mu.Unlock()
		if !reflect.DeepEqual(gotShutdowns, []string{"acpi", "force"}) {
			t.Fatalf("shutdown sequence = %v, want [acpi force]", gotShutdowns)
		}
	})

	t.Run("exit_code_classification", func(t *testing.T) {
		if st := ClassifyExitCode(0, nil); st.Reason != "poweroff" {
			t.Fatalf("code 0 -> %+v", st)
		}
		if st := ClassifyExitCode(10, errors.New("exit 10")); st.Reason != "reboot" || st.Code != 10 {
			t.Fatalf("code 10 -> %+v", st)
		}
		if st := ClassifyExitCode(2, errors.New("exit 2")); st.Reason != "error" || st.Code != 2 {
			t.Fatalf("code 2 -> %+v", st)
		}
	})
}

func makeTestBootFiles(t *testing.T) (kernel, initrd, disk, userData, metaData string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	return write("vmlinuz", "fake-kernel"),
		write("initrd.img", "fake-initrd"),
		write("root.raw", "fake-raw-disk"),
		write("user-data", "#cloud-config\n"),
		write("meta-data", "instance-id: test\n")
}

func TestDriverCreateConfigIsolationEndpointsAndLifecycle(t *testing.T) {
	dataRoot := t.TempDir()
	kernel, initrd, disk, userData, metaData := makeTestBootFiles(t)
	launcher := newFakeLauncher(fakeVMMBehavior{sshHostPort: 55122})

	drv := Options{
		DataRoot:            func() string { return dataRoot },
		Launcher:            launcher,
		ACPIShutdownTimeout: 100 * time.Millisecond,
	}.NewDriver()
	defer drv.Close()
	ctx := context.Background()

	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "ubuntu-dev",
		Options: map[string]any{
			"kernel":               kernel,
			"initrd":               initrd,
			"cmdline":              "console=ttyS0 root=/dev/vda1 rw",
			"disk":                 disk,
			"cpus":                 4,
			"memory_mib":           2048,
			"distro":               "ubuntu",
			"ssh_user":             "ubuntu",
			"net_enabled":          true,
			"ssh_port":             22,
			"cloud_init_user_data": userData,
			"cloud_init_meta_data": metaData,
		},
	}
	if err := drv.Create(ctx, req, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(dataRoot, "vms", "linux-vmm", "ubuntu-dev")
	if got := driver.ReadOwnerDriver(vmDir); got != DriverID {
		t.Fatalf("owner marker = %q, want %q", got, DriverID)
	}
	if _, err := os.Stat(filepath.Join(vmDir, "vm.toml")); !os.IsNotExist(err) {
		t.Fatal("reims-vmm driver must NEVER create vm.toml")
	}

	rawJSON, err := os.ReadFile(filepath.Join(vmDir, configFilename))
	if err != nil {
		t.Fatalf("read reims-vmm.json: %v", err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(rawJSON, &persisted); err != nil {
		t.Fatalf("unmarshal reims-vmm.json: %v", err)
	}
	if persisted["schema"] != float64(1) || persisted["cpus"] != float64(4) || persisted["memory_mib"] != float64(2048) {
		t.Fatalf("unexpected reims-vmm.json: %s", string(rawJSON))
	}
	for _, key := range []string{"boot", "disks", "cloud_init", "net"} {
		if _, ok := persisted[key]; !ok {
			t.Fatalf("reims-vmm.json missing required key %q: %s", key, string(rawJSON))
		}
	}

	// Start and verify dynamic SSH endpoint, CapHosted PID=nil, serial console & logs.
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "ubuntu-dev")}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	vm, err := drv.Show(ctx, "ubuntu-dev")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if vm.State != "running" || vm.PID != nil || vm.SSHPort != 55122 {
		t.Fatalf("unexpected running VMInfo: %+v", vm)
	}
	listed, err := drv.List(ctx)
	if err != nil || len(listed) != 1 || !listed[0].ListIncludesSession {
		t.Fatalf("running List = %+v, err=%v", listed, err)
	}
	listed[0].ListIncludesSession = false
	if !reflect.DeepEqual(listed[0], vm) {
		t.Fatalf("live List and Show disagree: %+v vs %+v", listed[0], vm)
	}
	if vm.GuestOS == nil || vm.GuestOS.Family != driver.GuestFamilyLinux || vm.GuestOS.Arch != "amd64" {
		t.Fatalf("unexpected GuestOS: %+v", vm.GuestOS)
	}
	eps, err := drv.Endpoints(ctx, "ubuntu-dev")
	if err != nil || len(eps) != 1 || eps[0].Kind != driver.EndpointSSH || eps[0].Host != "127.0.0.1" || eps[0].Port != 55122 || !eps[0].Ready {
		t.Fatalf("Endpoints = %+v, err=%v", eps, err)
	}
	if err := drv.SerialWrite(ctx, "ubuntu-dev", "echo hi\n"); err != nil {
		t.Fatalf("SerialWrite: %v", err)
	}
	serialLog, err := drv.ReadLogs(ctx, "ubuntu-dev", true)
	if err != nil || !strings.Contains(serialLog, "echo hi") {
		t.Fatalf("ReadLogs(serial=true) = %q, err=%v", serialLog, err)
	}

	// Stop -> stopped, endpoints empty.
	if err := drv.Stop(ctx, "ubuntu-dev", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	vm, err = drv.Show(ctx, "ubuntu-dev")
	if err != nil || vm.State != "stopped" || len(vm.Endpoints) != 0 {
		t.Fatalf("stopped VMInfo = %+v, err=%v", vm, err)
	}

	// Set updates persisted config.
	if err := drv.Set(ctx, driver.SetRequest{
		Name:    "ubuntu-dev",
		Changes: map[string]any{"cpus": 6, "memory_mib": 4096},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Set: %v", err)
	}
	vm, err = drv.Show(ctx, "ubuntu-dev")
	if err != nil || vm.CPUs != 6 || vm.Memory != "4G" {
		t.Fatalf("updated VMInfo = %+v, err=%v", vm, err)
	}

	if err := drv.Delete(ctx, "ubuntu-dev", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Fatalf("VM directory %s still exists after Delete", vmDir)
	}
}

func TestCreatePlanReadOnlyAndWHPXGated(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "nonexistent-root")
	drv := Options{DataRoot: func() string { return dataRoot }}.NewDriver()

	if _, ok := driver.CreatePlanProviderOf(drv); !ok {
		t.Fatal("reims-vmm driver must satisfy capability-gated CreatePlanProviderOf")
	}

	spec, err := drv.CreatePlan(context.Background(), driver.CreatePlanInput{
		DriverID: drv.ID(),
		Distro:   "debian",
		Host: host.Report{
			LogicalCPUs: 16,
			TotalRAMGB:  32,
			WHPX:        host.WHPXReady,
		},
		ExistingNames: []string{"linux-debian"},
	})
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	if !spec.HostReady || spec.RecommendedName != "linux-debian-2" || spec.SourceMode != "linux-direct" || spec.CPUs != 4 {
		t.Fatalf("unexpected CreatePlanSpec: %+v", spec)
	}
	if _, err := os.Stat(dataRoot); !os.IsNotExist(err) {
		t.Fatalf("CreatePlan must be read-only and never create %s", dataRoot)
	}

	unready, err := drv.CreatePlan(context.Background(), driver.CreatePlanInput{
		Host: host.Report{WHPX: host.WHPXHypervisorOff},
	})
	if err != nil || unready.HostReady || unready.HostReadinessReason == "" {
		t.Fatalf("unready CreatePlan = %+v, err=%v", unready, err)
	}
}

type vmmSuiteAdapter struct{ d *Driver }

func convertSuite[T any](in any) (T, error) {
	var out T
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

func (a vmmSuiteAdapter) ID() string             { return a.d.ID() }
func (a vmmSuiteAdapter) Capabilities() []string { return a.d.Capabilities() }
func (a vmmSuiteAdapter) List(ctx context.Context) ([]drivertest.VMInfo, error) {
	vms, err := a.d.List(ctx)
	if err != nil {
		return nil, err
	}
	return convertSuite[[]drivertest.VMInfo](vms)
}
func (a vmmSuiteAdapter) Show(ctx context.Context, name string) (drivertest.VMInfo, error) {
	vm, err := a.d.Show(ctx, name)
	if err != nil {
		return drivertest.VMInfo{}, err
	}
	return convertSuite[drivertest.VMInfo](vm)
}
func (a vmmSuiteAdapter) ValidateCreate(ctx context.Context, req drivertest.CreateRequest) []drivertest.ValidationIssue {
	issues := a.d.ValidateCreate(ctx, driver.CreateRequest{DriverID: req.DriverID, Name: req.Name, Dir: req.Dir, Options: req.Options})
	out, _ := convertSuite[[]drivertest.ValidationIssue](issues)
	return out
}
func (a vmmSuiteAdapter) Create(ctx context.Context, req drivertest.CreateRequest) error {
	return a.d.Create(ctx, driver.CreateRequest{DriverID: req.DriverID, Name: req.Name, Dir: req.Dir, Options: req.Options}, io.Discard, io.Discard)
}
func (a vmmSuiteAdapter) Start(ctx context.Context, name string) error {
	_, err := a.d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(a.d.ID(), name), Stdout: io.Discard, Stderr: io.Discard})
	return err
}
func (a vmmSuiteAdapter) Stop(ctx context.Context, name string, force bool) error {
	return a.d.Stop(ctx, name, force, io.Discard, io.Discard)
}
func (a vmmSuiteAdapter) Delete(ctx context.Context, name string, keepFiles bool) error {
	return a.d.Delete(ctx, name, keepFiles, io.Discard, io.Discard)
}
func (a vmmSuiteAdapter) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	return a.d.ReadLogs(ctx, name, serial)
}
func (a vmmSuiteAdapter) ListSnapshots(ctx context.Context, name string) ([]drivertest.DiskSnapshot, error) {
	snaps, err := a.d.ListSnapshots(ctx, name)
	if err != nil {
		return nil, err
	}
	return convertSuite[[]drivertest.DiskSnapshot](snaps)
}
func (a vmmSuiteAdapter) RunSnapshot(ctx context.Context, name, operation, snapName string) error {
	return a.d.RunSnapshot(ctx, name, operation, snapName, io.Discard, io.Discard)
}
func (a vmmSuiteAdapter) CloneCoW(ctx context.Context, source, clone string) error {
	_, err := a.d.CloneCoWWithInfo(ctx, source, clone, io.Discard, io.Discard)
	return err
}

func TestVMMDriverPassesContractSuite(t *testing.T) {
	dataRoot := t.TempDir()
	peerRoot := t.TempDir()
	kernel, initrd, disk, _, _ := makeTestBootFiles(t)

	drv := Options{
		DataRoot:            func() string { return dataRoot },
		Launcher:            newFakeLauncher(fakeVMMBehavior{}),
		ACPIShutdownTimeout: 100 * time.Millisecond,
	}.NewDriver()
	defer drv.Close()

	peer := Options{
		DriverID:            "reims.driver.linux-vmm-peer",
		DataRoot:            func() string { return peerRoot },
		Launcher:            newFakeLauncher(fakeVMMBehavior{}),
		ACPIShutdownTimeout: 100 * time.Millisecond,
	}.NewDriver()
	defer peer.Close()

	drivertest.Run(t, drivertest.Config{
		Driver:     vmmSuiteAdapter{drv},
		PeerDriver: vmmSuiteAdapter{peer},
		VMName:     "drivertest-vmm",
		CreateOptions: map[string]any{
			"kernel": kernel,
			"initrd": initrd,
			"disk":   disk,
			"distro": "ubuntu",
		},
		Settle: 5 * time.Second,
	})
}
