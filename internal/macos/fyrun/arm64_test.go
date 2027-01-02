package fyrun

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestArm64LaunchOptionsBuildAndCheckHelp(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	media := Arm64Media{
		CPUs:       4,
		MemoryMiB:  8192,
		Firmware:   write("AVPBooter.bin"),
		Aux:        write("vmapple-aux.img"),
		Disk:       write("disk.qcow2"),
		ECID:       "bef438ead01a47b6",
		ConfigBlob: write("config.cpio") + "@0x120000000",
		PoolMiB:    512,
	}
	opts := Arm64LaunchOptions{
		Name:          "arm-macos",
		VMDir:         dir,
		Resolution:    "1920x1080",
		Network:       true,
		MACAddress:    "52:54:00:3C:CE:59",
		SSHPort:       2222,
		PortForwards:  []string{"127.0.0.1:8080:80"},
		Audio:         true,
		Borderless:    true,
		WindowTitle:   "macOS ARM64",
		Graphics:      write("reims_vgpu_c.dll"),
		LoadStatePath: filepath.Join(dir, "fyrun.vmstate"),
	}

	args, err := opts.BuildManagedArgs(media, []string{dir}, `\\.\pipe\reims-fyrun-test`, filepath.Join(dir, "serial.log"))
	if err != nil {
		t.Fatalf("BuildManagedArgs: %v", err)
	}
	if args[0] != "arm64" {
		t.Fatalf("args[0] = %q, want arm64", args[0])
	}
	for _, want := range []string{
		"--machine-profile", "vmapple",
		"--ecid", "0xbef438ead01a47b6",
		"--serial", Arm64SerialNumber("0xbef438ead01a47b6"),
		"--engine", "auto",
		"--pauth", "full",
		"--realtime",
		"--reims-gpu-lib", opts.Graphics,
		"--display", "1920x1080",
		"--pool-mib", "512",
		"--window", "--native-fullscreen", "--window-title", "macOS ARM64",
		"--net-mode", "nat", "--net-mac", "52:54:00:3c:ce:59",
		"--port-forward", "127.0.0.1:8080:80",
		"--port-forward", "127.0.0.1:2222:22",
		"--usb-uac", "--load-blob", media.ConfigBlob, "--load-state", opts.LoadStatePath,
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %q in args %v", want, args)
		}
	}

	help := strings.Join([]string{
		"--machine-profile", "--firmware", "--ecid", "--serial", "--cpus", "--memory-mib",
		"--engine", "--pauth", "--realtime", "--vmapple-aux", "--virtio-blk",
		"--backing-root", "--reims-gpu-lib", "--display", "--pool-mib",
		"--control", "--serial-log", "--quiet-serial", "--load-blob",
		"--window", "--native-fullscreen", "--window-title",
		"--net-mode", "switch:<ep>", "--net-mac", "--port-forward",
		"--usb-uac", "--load-state",
	}, " ")
	if err := opts.CheckManagedHelp(help, media); err != nil {
		t.Fatalf("CheckManagedHelp: %v", err)
	}
	missing := strings.ReplaceAll(help, "--port-forward", "")
	if err := opts.CheckManagedHelp(missing, media); err == nil {
		t.Fatal("CheckManagedHelp accepted missing --port-forward")
	}
}

func TestConsoleClientEvdevCode(t *testing.T) {
	c := ConsoleClient{}
	for name, want := range map[string]uint16{
		"a": 30, "KeyA": 30, "z": 44,
		"1": 2, "0": 11, "Digit5": 6,
		"ret": 28, "Enter": 28, "esc": 1, " ": 57,
		"f1": 59, "f12": 88, "f13": 183, "f24": 194,
		"meta_l": 125, "cmd": 125, "ArrowUp": 103,
	} {
		got, err := c.EvdevCode(name)
		if err != nil || got != want {
			t.Fatalf("EvdevCode(%q) = (%d, %v), want %d", name, got, err, want)
		}
	}
	if _, err := c.EvdevCode("nonexistent_key"); err == nil {
		t.Fatal("accepted unknown evdev key")
	}
}

func TestBackingRootsCoverDisksOutsideDataRoot(t *testing.T) {
	dataRoot, vmDir, baseDir, extraDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	base := filepath.Join(baseDir, "base.qcow2")
	disk := filepath.Join(vmDir, "disk.qcow2")
	writeQCOW2Header(t, base, "")
	writeQCOW2Header(t, disk, base)
	if got, err := backingRoots("  --backing-root <dir>  One folder\n  --port-forward  repeatable", dataRoot, disk); err != nil || !slices.Equal(got, []string{dataRoot}) {
		t.Fatalf("older runtime roots = (%q, %v)", got, err)
	}
	got, err := backingRoots("  --backing-root <dir>  Folders (repeatable)", dataRoot, disk, filepath.Join(vmDir, "opencore.img"), filepath.Join(extraDir, "data.img"), `\\.\PhysicalDrive1`)
	if want := []string{vmDir, baseDir, extraDir, dataRoot}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("roots = (%q, %v), want %q", got, err, want)
	}
	if args := appendBackingRoots(nil, got[2:]); !slices.Equal(args, []string{"--backing-root", extraDir, "--backing-root", dataRoot}) {
		t.Fatalf("args = %q", args)
	}
}

// writeQCOW2Header writes just enough of an image to name its backing file.
func writeQCOW2Header(t *testing.T, path, backing string) {
	t.Helper()
	b := make([]byte, 512)
	binary.BigEndian.PutUint32(b[0:], 0x514649fb)
	binary.BigEndian.PutUint32(b[4:], 3)
	if backing != "" {
		binary.BigEndian.PutUint64(b[8:], 104)
		binary.BigEndian.PutUint32(b[16:], uint32(len(backing)))
		copy(b[104:], backing)
	}
	binary.BigEndian.PutUint32(b[20:], 16)
	binary.BigEndian.PutUint32(b[100:], 104)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestArm64SerialNumberIsStablePerECID(t *testing.T) {
	a, b := Arm64SerialNumber("0xbef438ead01a47b6"), Arm64SerialNumber("0xbef438ead01a47b7")
	if a != Arm64SerialNumber("0xbef438ead01a47b6") || a == b {
		t.Fatalf("serials = %q, %q: want stable and distinct", a, b)
	}
	if len(a) != 12 || !strings.HasPrefix(a, "FYRUN") {
		t.Fatalf("serial = %q, want 12 characters starting with FYRUN", a)
	}
}
