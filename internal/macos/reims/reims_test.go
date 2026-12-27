package reims

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadConfiguredResolution(t *testing.T) {
	dir := t.TempDir()
	if raw, found := ReadConfiguredResolution(dir); found || raw != "" {
		t.Fatalf("missing vm.toml = %q, %t", raw, found)
	}
	const want = " 3200x1800, 2560x1440 "
	content := "[display]\nresolution = '" + want + "'\n"
	path := filepath.Join(dir, "vm.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if raw, found := ReadConfiguredResolution(dir); !found || raw != want {
		t.Fatalf("resolution = %q, %t, want %q, true", raw, found, want)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != content {
		t.Fatalf("vm.toml = %q, %v, want %q", raw, err, content)
	}
}

func TestAutoResolutionRemainsClientSide(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		create, err := BuildCreateArgs(CreateOpts{Name: "test", AutoResolution: &enabled})
		if err != nil || strings.Join(create, " ") != "create test" {
			t.Fatalf("create args = %v, %v", create, err)
		}
		opts := SetOpts{Name: "test", AutoResolution: &enabled}
		set, err := BuildSetArgs(opts)
		if err != nil || strings.Join(set, " ") != "set test" || HasCtlSetChanges(opts) {
			t.Fatalf("sidecar-only set args = %v, %v, has ctl changes = %t", set, err, HasCtlSetChanges(opts))
		}
	}
}

func TestBuildCreateArgs(t *testing.T) {
	logs := true
	args, err := BuildCreateArgs(CreateOpts{
		Name:     "dev-mac",
		Dir:      `D:\VMs\dev-mac`,
		MacOS:    "tahoe",
		CPUs:     8,
		Memory:   "16G",
		DiskSize: "128G",
		GPU:      `C:\nv-vk64.json`,
		Logs:     &logs,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{
		"create", "dev-mac",
		"--dir", `D:\VMs\dev-mac`,
		"--macos", "tahoe",
		"--cpus", "8",
		"--memory", "16G",
		"--disk-size", "128G",
		"--gpu", `C:\nv-vk64.json`,
		"--logs", "true",
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args mismatch:\n got: %v\nwant: %v", args, want)
	}
}

func TestParseShowRedactsMACAndDetectsInstaller(t *testing.T) {
	sample := `m0
  state         stopped
  kind          x86-64 macOS guest (q35 and OpenCore, WHPX)
  directory     D:\Data\vms\m0
  cpus          8
  memory        12G
  disk          disk.qcow2 (qcow2, SATA)
  graphics      reims-vgpu, its own GPU device and macOS drivers
  display       one, in a window opening at 1920x1080, whose size the guest follows
  gpu           automatic: the only GPU, or a discrete one before an integrated one
  opencore      D:\Data\vms\m0\opencore.qcow2
  installer     D:\Data\vms\m0\installer.img
  cpu model     Skylake-Client-noTSX-IBRS
  audio         on
  network       user, mac 52:54:00:12:34:56
  logs          on (info)
  stop timeout  90 s`
	d := ParseShow("m0", sample)
	if d.CPUs != 8 || d.Memory != "12G" || d.Resolution != "1920x1080" || !d.HasInstaller {
		t.Fatalf("unexpected parsed detail: %+v", d)
	}
	if d.NetworkSummary == "" || d.NetworkSummary == "user, mac 52:54:00:12:34:56" {
		t.Fatalf("expected MAC to be redacted, got %q", d.NetworkSummary)
	}
}

func TestParseShowExpandsHomeRelativePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	vm := filepath.Join("Documents", "MacEmu", "data", "reims-ctl", "vms", "macos-15")
	image := filepath.Join("Documents", "MacEmu", "data", "reims-ctl", "installers", "macOS-Sequoia-15.7-offline-installer.img")
	tilde := "~" + string(filepath.Separator)
	d := ParseShow("macos-15", "  directory  "+tilde+vm+"\n  installer  "+tilde+image+"\n  qmp socket  "+tilde+"reported.qmp\n")
	if got := d.ControlSocket(t.TempDir()).Resolve(); got != filepath.Join(home, "reported.qmp") {
		t.Fatalf("show socket = %q", got)
	}
	if want := filepath.Join(home, vm); d.Directory != want {
		t.Errorf("VM directory = %q, want %q", d.Directory, want)
	}
	if want := filepath.Join(home, image); !d.HasInstaller || d.InstallerPath != want {
		t.Errorf("installer attached = %t, path = %q, want attached at %q", d.HasInstaller, d.InstallerPath, want)
	}
	d = ParseShow("macos-15", "  directory  ~\n  installer  none\n")
	if d.Directory != home || d.HasInstaller {
		t.Errorf("VM directory = %q, want %q, installer attached = %t, want false", d.Directory, home, d.HasInstaller)
	}
}

func TestOfflineCreateTurnsNetworkOff(t *testing.T) {
	args, err := BuildCreateArgs(CreateOpts{Name: "m1", MacOS: "26.7.3", Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	if got != "create m1 --macos 26.7.3 --offline --network false" {
		t.Fatalf("args = %q", got)
	}
	on := true
	args, _ = BuildCreateArgs(CreateOpts{Name: "m1", MacOS: "26.7.3", Offline: true, Network: &on})
	if got := strings.Join(args, " "); !strings.HasSuffix(got, "--network true") {
		t.Fatalf("explicit network kept: %q", got)
	}
	args, _ = BuildCreateArgs(CreateOpts{Name: "m1", Installer: `D:\i.img`, Offline: true})
	if got := strings.Join(args, " "); strings.Contains(got, "--offline") {
		t.Fatalf("--offline only goes with --macos: %q", got)
	}
}

func TestParseShowCaptureOffAndInlineSSHPort(t *testing.T) {
	sample := `macos-tahoe
  state         running, pid 1234
  cpus          8
  memory        16G
  disk          disk.qcow2 (qcow2, NVMe)
  display       one, in a window opening at 1920x1080, whose size the guest follows
  capture       off: the windows never capture the mouse or the keyboard
  network       user, mac 52:54:00:3c:ce:59, ssh on 127.0.0.1:2222`
	d := ParseShow("macos-tahoe", sample)
	if d.Capture {
		t.Fatalf("expected Capture=false for 'off: ...', got true")
	}
	if d.SSHPort != 2222 {
		t.Fatalf("expected SSHPort=2222, got %d", d.SSHPort)
	}
}

func TestParseShowStateDropsPID(t *testing.T) {
	for raw, want := range map[string]string{
		"running (pid 22032)": "running",
		"running, pid 1234":   "running",
		"stopped":             "stopped",
		"broken: no disk":     "broken",
	} {
		d := ParseShow("m0", "m0\n  state         "+raw+"\n  cpus          4")
		if d.State != want {
			t.Errorf("state %q parsed as %q, want %q", raw, d.State, want)
		}
	}
}

// reims-ctl 3731afd prints one display as "display  one, ..." and several as
// "displays  2, in 2 windows ..."; both must read back.
func TestParseShowDisplayCount(t *testing.T) {
	cases := []struct {
		line     string
		want     int
		wantRes  string
		borderle bool
	}{
		{"  display       one, in a window opening at 1920x1080, whose size the guest follows", 1, "1920x1080", false},
		{"  displays      2, in 2 windows opening at 1920x1080, whose sizes the guest follows", 2, "1920x1080", false},
		{"  displays      4, in 4 windows opening at 2560x1600, whose sizes the guest follows", 4, "2560x1600", false},
		// Borderless lines name no size; Resolution keeps its default.
		{"  displays      2, in 2 borderless windows, each filling its screen", 2, "1920x1080", true},
		{"  display       one, filling its screen, borderless", 1, "1920x1080", true},
	}
	for _, c := range cases {
		d := ParseShow("m0", "m0\n  state         stopped\n"+c.line+"\n")
		if d.Displays != c.want || d.Resolution != c.wantRes || d.Borderless != c.borderle {
			t.Errorf("%q: displays=%d res=%q borderless=%v, want %d %q %v", c.line, d.Displays, d.Resolution, d.Borderless, c.want, c.wantRes, c.borderle)
		}
	}
}

// Lines as reims-ctl 3731afd's describe (crates/reims-ctl/src/cli.rs) prints
// non-default settings.
func TestParseShowNonDefaultLines(t *testing.T) {
	text := "m0\n" +
		"  state         stopped\n" +
		"  disk          disk.qcow2 (qcow2, SATA)\n" +
		"  graphics      VMware SVGA, no GPU acceleration, in QEMU's window\n" +
		"  audio         none\n" +
		"  network       user, mac 52:54:00:12:34:56\n" +
		"  logs          on (trace)\n" +
		"  stop timeout  none: stop waits until the guest shuts down\n"
	d := ParseShow("m0", text)
	if d.Graphics != "vmware-svga" {
		t.Errorf("graphics = %q, want vmware-svga", d.Graphics)
	}
	if d.StopTimeout != 0 {
		t.Errorf("stop timeout = %d, want 0 (no limit)", d.StopTimeout)
	}
	if d.DiskController != "ahci" {
		t.Errorf("disk controller = %q, want ahci", d.DiskController)
	}
	if !d.Audio || d.AudioBackend != "none" {
		t.Errorf("audio = %v/%q, want on with backend none", d.Audio, d.AudioBackend)
	}
	if !d.Network || d.SSHPort != 0 {
		t.Errorf("network = %v ssh %d, want on with no ssh port", d.Network, d.SSHPort)
	}
	if !d.Logs || d.LogLevel != "trace" {
		t.Errorf("logs = %v/%q, want on (trace)", d.Logs, d.LogLevel)
	}
	if d := ParseShow("m0", "m0\n  graphics      reims-vgpu, its own GPU device and macOS drivers\n  stop timeout  30 s\n"); d.Graphics != "reims-vgpu" || d.StopTimeout != 30 {
		t.Errorf("reims-vgpu / 30 s parsed as %q / %d", d.Graphics, d.StopTimeout)
	}
}

func TestFixedDriverStoreICDShowAndSetArgs(t *testing.T) {
	for _, path := range []string{
		"C:\\Windows\\System32\\DriverStore\\FileRepository\\iigd_dch.inf_amd64_010a7b33a54cb65d\\igvk64.json",
		"C:\\Windows\\System32\\DriverStore\\FileRepository\\nv_dispig.inf_amd64_b45678ef\\ICD manifests\\nv-vk64.json",
	} {
		t.Run(path, func(t *testing.T) {
			const name = "m0"
			detail := ParseShow(name, name+"\n  state  stopped\n  graphics  reims-vgpu\n  gpu  "+path+"\n")
			if detail.GPU != path || detail.Graphics != "reims-vgpu" || detail.State != "stopped" {
				t.Fatalf("unexpected VM detail: %+v", detail)
			}
			args, err := BuildSetArgs(SetOpts{Name: name, GPU: detail.GPU})
			want := []string{"set", name, "--gpu", path}
			if err != nil || !reflect.DeepEqual(args, want) {
				t.Fatalf("BuildSetArgs() = %q, %v, want %q, nil", args, err, want)
			}
		})
	}
}

func TestIsOfflineInstallerPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`D:\ReimsData\installers\macOS-Sequoia-15.8.4-24H326-offline-installer.img`, true},
		{`offline-installer-tahoe.img`, true},
		{`D:\Images\Install_macOS_Sequoia_15.8.3(24H241).dmg`, false},
		{`D:\Images\macOS-Sequoia-offline-installer.dmg`, false},
		{`D:\ReimsData\vms\macos\installer.img`, false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsOfflineInstallerPath(tc.path); got != tc.want {
			t.Errorf("IsOfflineInstallerPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
