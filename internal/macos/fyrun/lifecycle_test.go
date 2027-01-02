package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestManagedEnvDoesNotInheritDesktopCloseTarget(t *testing.T) {
	t.Setenv("REIMS_GO_VM_CLOSE_NAME", "other")
	t.Setenv("REIMS_GO_VM_CLOSE_EXE", "old.exe")
	t.Setenv("REIMS_GO_VM_CLOSE_PID", "42")
	for _, v := range managedEnv(nil) {
		if strings.HasPrefix(v, "REIMS_GO_VM_CLOSE_") {
			t.Fatal(v)
		}
	}
	if !slices.Contains(managedEnv([]string{"REIMS_GO_VM_CLOSE_NAME=vm"}), "REIMS_GO_VM_CLOSE_NAME=vm") {
		t.Fatal("desktop callback dropped")
	}
}

func TestManagedArgsAndCapabilityCheck(t *testing.T) {
	media := GuestMedia{
		CPUs: 8, MemoryMiB: 8192,
		Disk: "disk.qcow2", OpenCore: "opencore.qcow2",
		FirmwareCode: "OVMF_CODE.fd", Vars: "OVMF_VARS.fd",
	}
	sharedDir := t.TempDir()
	opts := LaunchOptions{
		Name: "tahoe", Resolution: "1920x1080@60",
		Network: true, MACAddress: "52:54:00:AB:CD:EF", SSHPort: 2222,
		Audio: true, AudioBackend: "auto",
		Headless:            false,
		Borderless:          true,
		WindowTitle:         "macOS Tahoe",
		Trackpad:            true,
		USBHostPath:         `\\?\usb#vid_1234&pid_5678#0001#{a5dcbf10-6530-11d2-901f-00c04fb951ed}`,
		WirelessBusEndpoint: "reims-rf-test",
		VirtioFS:            &VirtioFSExport{Tag: "share", HostDir: sharedDir, ReadOnly: true},
		ExtraNVMe: []NVMeAttach{
			{Path: "/isos/installer.img", ReadOnly: true},
			{Path: "/vms/tahoe/data.qcow2", ReadOnly: false},
		},
		Graphics: "reims_vgpu_c.dll", ROM: "ReimsGraphics.rom",
	}
	endpoint := ControlEndpoint("/vms/tahoe")
	args, err := opts.BuildManagedArgs(media, []string{"/root"}, endpoint, "/vms/tahoe/logs/fyrun-serial.log")
	if err != nil {
		t.Fatalf("BuildManagedArgs: %v", err)
	}
	for _, forbidden := range []string{"--applesmc-osk", "--applesmc-osk-file"} {
		if slices.Contains(args, forbidden) {
			t.Fatalf("VirtualSMC mode must not pass %q: %q", forbidden, args)
		}
	}
	for _, want := range []string{
		"--window", "--native-fullscreen", "--window-title", "macOS Tahoe",
		"--virtio-sound", "--usb-trackpad",
		"--usb-host", `\\?\usb#vid_1234&pid_5678#0001#{a5dcbf10-6530-11d2-901f-00c04fb951ed}`,
		"--wireless-bus", "reims-rf-test",
		"--virtio-fs", "share=" + filepath.Clean(sharedDir) + ":ro",
		"--net-mode", "nat",
		"--net-mac", "52:54:00:ab:cd:ef",
		"--port-forward", "127.0.0.1:2222:22",
		"--display", "1920x1080",
		"--nvme-extra", "/isos/installer.img,ro",
		"/vms/tahoe/data.qcow2",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %q in %q", want, args)
		}
	}
	extraCount := 0
	for _, a := range args {
		if a == "--nvme-extra" {
			extraCount++
		}
	}
	if extraCount != 2 {
		t.Fatalf("expected 2 repeatable --nvme-extra flags, got %d in %q", extraCount, args)
	}

	help := strings.Join(args, " ")
	if err := opts.CheckManagedHelp(help); err != nil {
		t.Fatalf("CheckManagedHelp failed on full args: %v", err)
	}
	for _, required := range []string{"--window", "--native-fullscreen", "--window-title", "--net-mac", "--nvme-extra", "--port-forward", "--virtio-sound", "--usb-trackpad", "--usb-host", "--wireless-bus", "--virtio-fs"} {
		stripped := strings.ReplaceAll(help, required, "--other-flag")
		if err := opts.CheckManagedHelp(stripped); err == nil {
			t.Fatalf("expected CheckManagedHelp to fail closed when %s is missing", required)
		}
	}

	opts.Headless = true
	opts.AudioBackend = "none"
	opts.Trackpad = false
	opts.USBHostPath = ""
	opts.WirelessBusEndpoint = ""
	opts.VirtioFS = nil
	opts.Network = false
	opts.MACAddress = ""
	opts.SSHPort = 0
	opts.ExtraNVMe = nil
	headlessArgs, err := opts.BuildManagedArgs(media, []string{"/root"}, endpoint, "/vms/tahoe/logs/fyrun-serial.log")
	if err != nil {
		t.Fatalf("BuildManagedArgs(headless): %v", err)
	}
	for _, forbidden := range []string{"--window", "--window-title", "--virtio-sound", "--usb-trackpad", "--usb-host", "--wireless-bus", "--virtio-fs", "--net-mode", "--net-mac", "--port-forward", "--nvme-extra"} {
		if slices.Contains(headlessArgs, forbidden) {
			t.Fatalf("unexpected %q in headless/no-net/no-audio args: %q", forbidden, headlessArgs)
		}
	}
}

func TestValidateLaunchOptionsFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		opts LaunchOptions
	}{
		{"ssh_without_net", LaunchOptions{Network: false, SSHPort: 2222}},
		{"ssh_port_range", LaunchOptions{Network: true, SSHPort: 70000}},
		{"mac_without_net", LaunchOptions{Network: false, MACAddress: "52:54:00:12:34:56"}},
		{"mac_invalid", LaunchOptions{Network: true, MACAddress: "not-a-mac"}},
		{"mac_multicast", LaunchOptions{Network: true, MACAddress: "01:00:5e:00:00:01"}},
		{"mac_zero", LaunchOptions{Network: true, MACAddress: "00:00:00:00:00:00"}},
		{"audio_wav", LaunchOptions{Audio: true, AudioBackend: "wav"}},
		{"bad_resolution", LaunchOptions{Resolution: "nonsense"}},
		{"tiny_resolution", LaunchOptions{Resolution: "320x240"}},
		{"empty_extra_nvme", LaunchOptions{ExtraNVMe: []NVMeAttach{{Path: "  "}}}},
		{"extra_nvme_raw_suffix", LaunchOptions{ExtraNVMe: []NVMeAttach{{Path: "disk.img,ro"}}}},
		{"control_char_title", LaunchOptions{WindowTitle: "bad\ntitle"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.opts.Validate(); err == nil {
				t.Fatalf("Validate(%+v) succeeded, want fail-closed error", tc.opts)
			}
			if _, err := tc.opts.BuildManagedArgs(GuestMedia{}, []string{"/root"}, ControlEndpoint("/vm"), "serial.log"); err == nil {
				t.Fatalf("BuildManagedArgs(%+v) succeeded, want fail-closed error", tc.opts)
			}
		})
	}
}

func TestPersistStateOrKillStopsProcessDirectlyOnWriteFailure(t *testing.T) {
	writeErr := errors.New("disk full")
	var killedPID int
	var killedCreatedAt int64
	state := RuntimeState{PID: 4242, CreatedAt: 1700000001}
	err := persistStateOrKill(
		filepath.Join(t.TempDir(), stateFileName),
		state,
		func(string, any, os.FileMode) error { return writeErr },
		func(pid int, createdAt int64) error {
			killedPID = pid
			killedCreatedAt = createdAt
			return nil
		},
	)
	if !errors.Is(err, writeErr) {
		t.Fatalf("expected write error, got %v", err)
	}
	if killedPID != 4242 || killedCreatedAt != 1700000001 {
		t.Fatalf("expected killVerifiedProcess(4242, 1700000001), got (%d, %d)", killedPID, killedCreatedAt)
	}
}

func TestResolveGraphicsUsesFyRunDirEnvAndXDGOnly(t *testing.T) {
	t.Setenv("REIMS_FYRUN_GPU_DLL", "")
	t.Setenv("REIMS_FYRUN_GPU_ROM", "")
	root := t.TempDir()
	fyrunDir := filepath.Join(root, "runtimes", "fyrun", "0.1.0")
	prebuilt := filepath.Join(root, "data", "reims-ctl", "prebuilt")
	if err := os.MkdirAll(filepath.Join(fyrunDir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prebuilt, 0o700); err != nil {
		t.Fatal(err)
	}
	wantDLL := filepath.Join(fyrunDir, "bin", "reims_vgpu_c.dll")
	wantROM := filepath.Join(prebuilt, "ReimsGraphics-test.rom")
	if err := os.WriteFile(wantDLL, []byte("dll"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantROM, []byte("rom"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := Manager{Config: &config.Config{DataRoot: root}}
	dll, rom, err := mgr.ResolveGraphics(fyrunDir)
	if err != nil || dll != wantDLL || rom != wantROM {
		t.Fatalf("ResolveGraphics = (%q, %q, %v), want (%q, %q, nil)", dll, rom, err, wantDLL, wantROM)
	}

	// Without DLL in fyrunDir or REIMS_FYRUN_GPU_DLL, ResolveGraphics must fail
	// closed rather than falling back to any legacy reims-ctl runtime directory.
	if _, _, err := mgr.ResolveGraphics(t.TempDir()); err == nil {
		t.Fatal("expected missing DLL error without ctlDir fallback")
	}
}

func TestParseSnapshotListAndRPCRoundTrip(t *testing.T) {
	raw := `[{"id":"1","name":"clean-install","vm_state_size":0,"date_sec":1700000000,"date_nsec":0,"icount":null}]`
	snaps, err := parseSnapshotList([]byte(raw))
	if err != nil || len(snaps) != 1 || snaps[0].Name != "clean-install" || snaps[0].CreatedAt != 1700000000 {
		t.Fatalf("parseSnapshotList = (%+v, %v)", snaps, err)
	}

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		buf := make([]byte, 1024)
		_, _ = server.Read(buf)
		_, _ = server.Write([]byte(`{"event":"ready","protocol":1}` + "\n"))
		_, _ = server.Write([]byte(`{"id":1,"result":{"pong":true}}` + "\n"))
	}()
	res, err := callRPCOnConn(context.Background(), client, "ping", nil)
	if err != nil {
		t.Fatalf("callRPCOnConn: %v", err)
	}
	var body map[string]bool
	if err := json.Unmarshal(res, &body); err != nil || !body["pong"] {
		t.Fatalf("unexpected RPC result: %s (%v)", res, err)
	}
}
func TestSwitchAndResumeRequireAdvertisedSupport(t *testing.T) {
	o := LaunchOptions{Headless: true, Network: true, BridgeSwitchEndpoint: "worker-42", LoadStatePath: "saved state"}
	args, err := o.BuildManagedArgs(GuestMedia{}, []string{"root"}, "endpoint", "serial")
	if err != nil {
		t.Fatal(err)
	}
	help := strings.Join(args, " ")
	if !strings.Contains(help, "--net-mode switch:worker-42") || !strings.Contains(help, "--load-state saved state") {
		t.Fatal(help)
	}
	if err = o.CheckManagedHelp(help); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"switch:", "--load-state"} {
		if err = o.CheckManagedHelp(strings.ReplaceAll(help, flag, "unsupported")); err == nil {
			t.Errorf("accepted missing %s", flag)
		}
	}
}

func TestPublishBeforeControlAndBridge(t *testing.T) {
	for _, fail := range []string{"control", "bridge", "timestamp", "none"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			child := &fakeManagedProcess{state: RuntimeState{PID: os.Getpid(), CreatedAt: 42}}
			if fail == "timestamp" {
				child.state.CreatedAt = 0
			}
			var calls []string
			check := func(stage string) error {
				if got := readStateJSON(t, dir); got != child.state {
					t.Fatalf("wrong state before %s: %+v", stage, got)
				}
				calls = append(calls, stage)
				if fail == stage {
					return errors.New(stage)
				}
				return nil
			}
			opts := LaunchOptions{VMDir: dir, BridgeWait: func(context.Context) error { return check("bridge") }}
			got, err := publishAndWait(t.Context(), opts, child, func(context.Context, string, int, int64, time.Duration) error { return check("control") })
			if fail == "none" {
				if got != child || err != nil || child.killed.Load() || strings.Join(calls, " ") != "control bridge" {
					t.Fatalf("calls=%v err=%v", calls, err)
				}
				return
			}
			if got != nil || err == nil || !child.killed.Load() {
				t.Fatalf("failed %s: result %v, error %v", fail, got, err)
			}
			if _, err = os.Stat(filepath.Join(dir, stateFileName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed handshake left runtime state")
			}
			if fail == "control" && len(calls) != 1 {
				t.Fatal(calls)
			}
		})
	}
}

func TestInspectRunningNeverRemovesStateBeforeReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateFileName)
	if err := os.WriteFile(path, []byte(`{"pid":2147483647,"created_at":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	m := Manager{}
	if m.IsRunning(dir) || m.CheckStopped(dir) != nil {
		t.Fatal("stale process blocked a fresh start")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("observer unlinked a runtime record", err)
	}
}
