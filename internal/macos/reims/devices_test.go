package reims

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func deviceTestCommand(t *testing.T, args []string) {
	switch args[0] {
	case "-device":
		fmt.Println(`name "nvme", bus PCI
name "virtio-net-pci", bus PCI
name "usb-host", bus usb-bus`)
	case "set":
		if len(args) != 4 || args[2] != "--extra-args" {
			t.Fatalf("unexpected args %q", args)
		}
		if err := os.WriteFile(filepath.Join(os.Getenv("REIMS_TEST_CTL_DIR"), "saved"), []byte(args[3]), 0600); err != nil {
			t.Fatal(err)
		}
	case "usb":
		if args[1] == "--help" {
			fmt.Println("USB (Linux and Windows)\n  --add <DEVICE>\n  --remove <DEVICE>")
		} else if len(args) == 2 {
			fmt.Println(" 1. [ ] Camera  [1234:5678]\n 2. [x] Audio  [aaaa:bbcc]  not plugged in")
		} else if slices.Equal(args, []string{"usb", "test", "--add", "1234:5678"}) {
			fmt.Println(" 1. [x] Camera  [1234:5678]")
		} else if slices.Equal(args, []string{"usb", "test", "--remove", "aaaa:bbcc"}) {
			fmt.Println(" 1. [ ] Audio  [aaaa:bbcc]")
		} else {
			t.Fatalf("unexpected USB command %q", args)
		}
	default:
		t.Fatalf("unexpected command %q", args)
	}
	os.Exit(0)
}

func devicesClient(t *testing.T) (Client, VMDetail) {
	c, dir := captureTestClient(t, "")
	c.Locale = i18n.EnUS
	c.qemuPath = c.Binary
	c.registryDir = dir
	c.imagesDir = filepath.Join(dir, "images")
	c.Env = append(c.Env, "REIMS_TEST_DEVICES=1")
	return c, VMDetail{Name: "test", Directory: dir, State: "stopped", Disk: "system.qcow2"}
}

func TestExtraDevicesRoundTrip(t *testing.T) {
	c, vm := devicesClient(t)
	original := []string{"-cpu", "host", "-netdev", "user,id=custom", "-device", "virtio-net-pci,netdev=custom", "-name", "a guest's name"}
	vm.ExtraArgs = JoinShellArgs(original)
	change := func(kind, value string) []ExtraDevice {
		t.Helper()
		got, err := c.ChangeExtraDevice(t.Context(), vm, kind, value)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(filepath.Join(vm.Directory, "saved"))
		if err != nil {
			t.Fatal(err)
		}
		vm.ExtraArgs = string(saved)
		parsed, err := ExtraDevices(vm.ExtraArgs)
		if err != nil || !slices.Equal(got, parsed) {
			t.Fatalf("readback %+v vs %+v, %v", parsed, got, err)
		}
		return got
	}
	change("nat", "10.0.3.0/24")
	change("nat", "192.168.44.0/24")
	path := filepath.Join(vm.Directory, "guest's data,x=1.img")
	second := filepath.Join(vm.Directory, "磁盘.raw")
	for _, p := range []string{path, second} {
		if err := os.WriteFile(p, make([]byte, 1024), 0600); err != nil {
			t.Fatal(err)
		}
		change("disk", p)
	}
	devices, err := ExtraDevices(vm.ExtraArgs)
	if err != nil || len(devices) != 4 || devices[2].Value != path || devices[3].Value != second || devices[0].ID == devices[1].ID {
		t.Fatalf("unexpected devices %+v %v", devices, err)
	}
	if NetworkMode(true, vm.ExtraArgs) != "nat" || NetworkMode(false, vm.ExtraArgs) != "off" {
		t.Fatal("primary network changed")
	}
	release, err := c.PrepareDevices(t.Context(), vm)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, err = c.ChangeExtraDevice(t.Context(), vm, "disk", path); err == nil {
		t.Fatal("accepted duplicate")
	}
	for _, d := range devices {
		change("detach", d.ID)
	}
	args, err := ShellArgs(vm.ExtraArgs)
	if err != nil || !slices.Equal(args, original) {
		t.Fatalf("lost custom args %q %v", args, err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal("detach removed image", err)
	}
}

func TestDeviceValidation(t *testing.T) {
	c, vm := devicesClient(t)
	for _, subnet := range []string{"10.0.2.0/24", "192.168.0.1/24", "10.1.0.0/16", "8.8.8.0/24", "fd00::/24", "10.1.1.0/24,hostfwd=tcp::123-:22", "10.1.1.0/24"} {
		if validNATNetwork(subnet, []ExtraDevice{{Kind: "nat", Value: "10.1.1.0/24"}}) {
			t.Errorf("accepted %s", subnet)
		}
	}
	for _, state := range []string{"paused", "running", "suspended", ""} {
		vm.State = state
		if _, err := c.ChangeExtraDevice(t.Context(), vm, "nat", "10.0.4.0/24"); err == nil {
			t.Errorf("editable in %q", state)
		}
	}
	for _, path := range []string{`\\.\PhysicalDrive2`, "relative.img", vm.Directory, filepath.Join(vm.Directory, "missing.qcow2")} {
		if _, err := c.dataDiskFormat(path); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	vm.State = "stopped"
	c.qemuPath = filepath.Join(vm.Directory, "missing.exe")
	if _, err := c.ChangeExtraDevice(t.Context(), vm, "nat", "10.0.4.0/24"); err == nil {
		t.Fatal("missing QEMU accepted")
	}
	if _, err := os.Stat(filepath.Join(vm.Directory, "saved")); !os.IsNotExist(err) {
		t.Fatal("changed configuration")
	}
	d := ExtraDevice{Kind: "nat", ID: "rgx-abcdefghijklmnop", Value: "10.1.2.0/24"}
	if _, ok := detachDevice(JoinShellArgs(d.args())+",romfile=", d.ID); ok {
		t.Fatal("removed a customized pair")
	}
}

func TestExtraDiskRejectsAliasAndMissingImage(t *testing.T) {
	c, vm := devicesClient(t)
	primary := vm.DiskPath()
	alias := filepath.Join(vm.Directory, "alias.raw")
	if err := os.WriteFile(primary, make([]byte, 1024), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(primary, alias); err != nil {
		t.Skip(err)
	}
	d := ExtraDevice{Kind: "disk", Format: "raw", ID: "rgx-abcdefghijklmnop", Value: alias}
	vm.ExtraArgs = JoinShellArgs(d.args())
	if _, err := c.PrepareDevices(t.Context(), vm); err == nil {
		t.Fatal("accepted hard-linked primary disk")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PrepareDevices(t.Context(), vm); err == nil {
		t.Fatal("missing data disk silently ignored")
	}
}

func TestPhysicalTargets(t *testing.T) {
	candidate := host.RawDiskCandidate{DevicePath: `\\.\PhysicalDrive3`, DiskNumber: 3, Identity: "disk-3", Offline: true, SizeBytes: 256 << 30}
	if got := installDisks([]host.RawDiskCandidate{candidate}); len(got) != 1 {
		t.Fatalf("eligible disk missing %+v", got)
	}
	for _, edit := range []func(*host.RawDiskCandidate){
		func(d *host.RawDiskCandidate) { d.Offline = false },
		func(d *host.RawDiskCandidate) { d.ReadOnly = true },
		func(d *host.RawDiskCandidate) { d.Identity = "" },
		func(d *host.RawDiskCandidate) { d.PartitionNumber = 1 },
		func(d *host.RawDiskCandidate) { d.DevicePath = `\\.\PhysicalDrive0` },
	} {
		bad := candidate
		edit(&bad)
		if len(installDisks([]host.RawDiskCandidate{bad})) != 0 {
			t.Errorf("unsafe candidate %+v", bad)
		}
	}
	if len(installDisks([]host.RawDiskCandidate{candidate, candidate})) != 0 {
		t.Fatal("accepted ambiguous hardware identity")
	}
	c, vm := devicesClient(t)
	if err := SavePhysicalBinding(vm.Directory, candidate.Identity); err != nil {
		t.Fatal(err)
	}
	vm.Disk = candidate.DevicePath + " (raw, NVMe)"
	if err := c.checkPhysicalBinding(vm); err == nil {
		t.Fatal("legacy runtime accepted physical disk")
	}
	args, err := BuildCreateArgs(CreateOpts{Name: "test", MacOS: "tahoe", Offline: true, Disk: candidate.DevicePath, DiskSize: "128G", PhysicalDiskID: candidate.Identity})
	if err != nil || !slices.Contains(args, "--offline") || !slices.Contains(args, "--macos") || !slices.Contains(args, "in-place") || slices.Contains(args, "--disk-size") || slices.Contains(args, candidate.Identity) {
		t.Fatalf("create args %q %v", args, err)
	}
}

func TestUSBChangesUseStableIDs(t *testing.T) {
	c, vm := devicesClient(t)
	status, err := c.SetUSB(t.Context(), vm.Name, "1234:5678", true)
	if err != nil || len(status.Devices) != 1 || !status.Devices[0].Selected {
		t.Fatalf("attach %+v %v", status, err)
	}
	status, err = c.SetUSB(t.Context(), vm.Name, "aaaa:bbcc", false)
	if err != nil || len(status.Devices) != 1 || status.Devices[0].Selected {
		t.Fatalf("detach %+v %v", status, err)
	}
	for _, id := range []string{"1", "--help", "ffff:ffff", "Camera"} {
		if _, err := c.SetUSB(t.Context(), vm.Name, id, true); err == nil {
			t.Fatalf("accepted stale or ambiguous ID %q", id)
		}
	}
	got := parseUSBStatus("Saved for next start\r\n 1. [x] A  [1234:aBCD]  port 1-2\r\n 2. [ ] B  [1234:abcd]  port 1-3\r\nGive test one with ...")
	if len(got.Devices) != 2 || !got.Devices[0].Ambiguous || !got.Devices[1].Ambiguous || got.Devices[1].Notes != "port 1-3" || got.Message != "Saved for next start" {
		t.Fatalf("%+v", got)
	}
	c.Env = append(c.Env, "REIMS_TEST_CTL_FAIL=usb")
	if _, err := c.ListUSB(t.Context(), vm.Name); err == nil || !strings.Contains(err.Error(), "USB") {
		t.Fatalf("unsupported USB: %v", err)
	}
}
