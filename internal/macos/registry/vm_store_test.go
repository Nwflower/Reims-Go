package registry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

const vmText = `name = 'mac'
profile = 'q35-x86_64'
cpus = 4
memory_mib = 8192
disk = 'disk.qcow2'
disk_format = 'qcow2'
extra_args = ['-device','some-device']
future = { flag = true, revision = 0x1a } # opaque
[q35]
opencore = 'OpenCore.img'
firmware_code = 'OVMF_CODE.fd'
firmware_vars = 'OVMF_VARS.fd'
disk_port = 3
feature = 'other build'
[display]
count = 2
resolution = '1920x1080'
borderless = false
refresh_rate = 59.94
[network]
enabled = true
mac = '52:54:00:aa:bb:cc'
ssh_port = 2222
[[network.forwards]]
host_port = 8888
guest_port = 80
extension = 'keep'
[audio]
enabled = true
input = 'off'
output = 'Headset'
new_output = [1, 2, 3]
[[usb]]
id = '1234:4567'
port = '1-2'
extra = true
[future_table.child]
version = 42
`

func testVM(t *testing.T) (Store, string) {
	t.Helper()
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "vm.toml"), vmText)
	return Store{Dir: t.TempDir()}, dir
}

func TestConfigRoundTripAndMedia(t *testing.T) {
	s, dir := testVM(t)
	path := filepath.Join(dir, "vm.toml")
	original, err := ReadVMConfig(dir)
	if err != nil || !original.CanAutoNVMe() {
		t.Fatal(err, original)
	}
	if err := s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { c["memory_mib"] = 12288; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, path); got != strings.Replace(vmText, "8192", "12288", 1) {
		t.Fatalf("unexpected changes:\n%s", got)
	}
	for _, media := range []string{"installer.img", `D:\Images\New Installer.img`} {
		if err := s.InsertMedia(t.Context(), dir, media); err != nil {
			t.Fatal(err)
		}
		c, err := ReadVMConfig(dir)
		if err != nil || c.CanAutoNVMe() || c.Table("q35")["installer"] != media {
			t.Fatal(c, err)
		}
	}
	if err := s.EjectMedia(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	final, err := ReadVMConfig(dir)
	original["memory_mib"] = int64(12288)
	if err != nil || !reflect.DeepEqual(original, final) {
		t.Fatalf("roundtrip %v: %+v", err, final)
	}
	if !strings.Contains(readText(t, path), "revision = 0x1a } # opaque") {
		t.Fatal("unknown inline table rewritten")
	}
}

func TestVMConfigCreateAndAbort(t *testing.T) {
	s, dir := testVM(t)
	c, err := ReadVMConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	created := t.TempDir()
	if err := s.CreateVMConfig(t.Context(), created, c); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateVMConfig(t.Context(), created, c); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	got, err := ReadVMConfig(created)
	if err != nil || !reflect.DeepEqual(c, got) {
		t.Fatal(got, err)
	}
	path := filepath.Join(dir, "vm.toml")
	abort := errors.New("abort")
	err = s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { delete(c, "network"); return abort })
	if !errors.Is(err, abort) || readText(t, path) != vmText {
		t.Fatal(err)
	}
	if err := s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { c["cpus"] = 0; return nil }); err == nil || readText(t, path) != vmText {
		t.Fatal(err)
	}
	writeText(t, path, "[bad")
	if err := s.InsertMedia(t.Context(), dir, "new.img"); err == nil || readText(t, path) != "[bad" {
		t.Fatal(err)
	}
}

func TestLegacyFieldMigration(t *testing.T) {
	s, dir := testVM(t)
	path := filepath.Join(dir, "vm.toml")
	raw := strings.NewReplacer("[q35]", "graphics='apple-gfx'\nvideo_acceleration=true\nqemu='old'\n[q35]\ninstaller_kind='img'\naccel='old'\ncpu='old'\ngraphics_rom='old'\nkeep_opencore=true",
		"count = 2", "count = 8\nhidpi=true\nrefresh=30", "2222", "0", "'off'", "'OFF'", "[[usb]]", "[usb]").Replace(vmText)
	writeText(t, path, raw)
	c, err := ReadVMConfig(dir)
	if err != nil || c["graphics"] != "reims-vgpu" || readText(t, path) != raw {
		t.Fatal(c, err)
	}
	if err := s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { c.Table("audio")["enabled"] = false; return nil }); err != nil {
		t.Fatal(err)
	}
	var saved VMConfig
	if err := toml.Unmarshal([]byte(readText(t, path)), &saved); err != nil {
		t.Fatal(err)
	}
	q := saved.Table("q35")
	for _, k := range []string{"installer_kind", "accel", "cpu", "graphics_rom", "keep_opencore"} {
		if _, ok := q[k]; ok {
			t.Fatalf("retained %q", k)
		}
	}
	display := saved.Table("display")
	if saved["qemu"] != nil || saved["video_acceleration"] != nil || display["hidpi"] != nil || display["refresh"] != nil || display["count"] != int64(4) || display["refresh_rate"] != 59.94 ||
		saved.Table("network")["ssh_port"] != nil || saved.Table("audio")["input"] != "off" || saved.Table("usb")["extra"] != true || q["feature"] != "other build" {
		t.Fatal(saved)
	}
}

func TestLegacyECID(t *testing.T) {
	s, dir := testVM(t)
	path := filepath.Join(dir, "vm.toml")
	raw := "name='arm'\ncpus=4\nmemory_mib=4096\nprofile='vmapple-arm64'\ndisk='disk'\n[vmapple]\naux='aux'\necid=13981697631839962497 # retained\n"
	writeText(t, path, raw)
	if err := s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, path); !strings.Contains(got, "0xc208f7eafebdc581") || !strings.Contains(got, "# retained") {
		t.Fatal(got)
	}
}

func TestGPUMigrationRequiresUniqueProbe(t *testing.T) {
	g := map[string]any{"driver_file": "a", "name": "card", "device_id": int64(34), "unknown": true}
	c := VMConfig{"gpu": g}
	gpu := GPUChoice{DriverFile: "a", Name: "card", VendorID: 0x1234, DeviceID: 34}
	if c.MigrateGPU([]GPUChoice{gpu, gpu}) || g["select"] != nil {
		t.Fatal("ambiguous match")
	}
	if !c.MigrateGPU([]GPUChoice{gpu}) || g["select"] != "1234:0022" || g["unknown"] != true || g["device_id"] != nil {
		t.Fatal(g)
	}
	if c.MigrateGPU([]GPUChoice{gpu}) {
		t.Fatal("overwrote explicit choice")
	}
	delete(g, "select")
	gpu.DriverFile = "b"
	gpu.ProbedThrough = []string{"a"}
	if !c.MigrateGPU([]GPUChoice{gpu}) || g["driver_file"] != "b" {
		t.Fatal(g)
	}
}

func TestInspectMarkersIsReadOnlyAndPreventsWrites(t *testing.T) {
	for _, marker := range []string{"suspend.vmstate", "suspend.json", "suspended", "suspended.part", ".reims-go-resume.json", "qemu.pid"} {
		t.Run(marker, func(t *testing.T) {
			s, dir := testVM(t)
			path := filepath.Join(dir, marker)
			if strings.HasPrefix(marker, "suspended") {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeText(t, path, strconv.Itoa(os.Getpid()))
			}
			state, err := InspectLegacyState(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := ErrSuspended
			switch marker {
			case "qemu.pid":
				want = ErrActiveVM
				if !state.ActivePID || state.PID != os.Getpid() {
					t.Fatal(state)
				}
			case "suspended":
				if !state.CTLSuspended {
					t.Fatal(state)
				}
			case "suspended.part":
				if !state.CTLSuspendedPart {
					t.Fatal(state)
				}
			case ".reims-go-resume.json":
				if !state.ResumePending {
					t.Fatal(state)
				}
			default:
				if !state.GoSuspended {
					t.Fatal(state)
				}
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
				t.Fatal(entries, err)
			}
			if err := s.EjectMedia(t.Context(), dir); !errors.Is(err, want) || readText(t, filepath.Join(dir, "vm.toml")) != vmText {
				t.Fatal(err)
			}
		})
	}
}

func TestSATAInstallerAndExternalDisks(t *testing.T) {
	for _, bus := range []string{"", "storage_bus='sata'", "disk_controller='ahci'", "disk_controller='nvme'"} {
		s, dir := testVM(t)
		path := filepath.Join(dir, "vm.toml")
		raw := strings.Replace(vmText, "[q35]", "[q35]\ninstaller='install.img'\n"+bus, 1)
		writeText(t, path, raw)
		state, err := InspectLegacyState(dir)
		if err != nil || state.ExternalDisk || state.MidInstallSATA == strings.Contains(bus, "nvme") {
			t.Fatal(bus, state, err)
		}
		if state.MidInstallSATA {
			err = s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { c.Table("q35")["disk_controller"] = "nvme"; return nil })
			if !errors.Is(err, ErrInstallerAttached) || readText(t, path) != raw {
				t.Fatal(err)
			}
		}
	}
	_, dir := testVM(t)
	for _, disk := range []string{"../shared.img", filepath.Join(t.TempDir(), "external.img"), `\\.\PhysicalDrive2`, `\\server\disk.img`, "https://example.invalid/disk"} {
		writeText(t, filepath.Join(dir, "vm.toml"), fmt.Sprintf("disk = '%s'\n", disk))
		state, err := InspectLegacyState(dir)
		if err != nil || !state.ExternalDisk {
			t.Fatal(disk, state, err)
		}
	}
	if externalDisk(dir, filepath.Join(dir, "local.img")) {
		t.Fatal("absolute VM-local disk marked external")
	}
}

func TestSymlinkedDiskAncestor(t *testing.T) {
	_, dir := testVM(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if !externalDisk(dir, "link/missing.img") {
		t.Fatal("link out of VM accepted")
	}
}

func TestStalePIDAndHostDisk(t *testing.T) {
	s, dir := testVM(t)
	path := filepath.Join(dir, "qemu.pid")
	writeText(t, path, "2147483647\n")
	writeText(t, filepath.Join(dir, "vm.toml"), vmText+"\n[[host_disk]]\npath='/dev/sdb'\n")
	state, err := InspectLegacyState(dir)
	if err != nil || !state.PIDFile || state.ActivePID || !state.ExternalDisk || !reflect.DeepEqual(state.ExternalDisks, []string{"/dev/sdb"}) {
		t.Fatal(state, err)
	}
	if err := s.InsertMedia(t.Context(), dir, "replacement.img"); err != nil {
		t.Fatal(err)
	}
	if readText(t, path) != "2147483647\n" {
		t.Fatal("stale PID removed")
	}
	writeText(t, path, "not a PID")
	if _, err := InspectLegacyState(dir); err == nil {
		t.Fatal("invalid PID was treated as stopped")
	}
}

func TestRejectedConfigChangesAreAtomic(t *testing.T) {
	s, dir := testVM(t)
	for name, change := range map[string]func(VMConfig){
		"duplicate SSH forward": func(c VMConfig) { c.Table("network")["ssh_port"] = 8888 },
		"invalid MAC":           func(c VMConfig) { c.Table("network")["mac"] = "incomplete" },
		"missing firmware":      func(c VMConfig) { delete(c.Table("q35"), "firmware_vars") },
		"invalid refresh":       func(c VMConfig) { c.Table("display")["refresh_rate"] = 1001.0 },
		"installer memory":      func(c VMConfig) { c["memory_mib"] = 2048; c.Table("q35")["installer"] = "install.img" },
		"invalid threads":       func(c VMConfig) { c["threads_per_core"] = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			err := s.UpdateVMConfig(t.Context(), dir, func(c VMConfig) error { change(c); return nil })
			if err == nil || readText(t, filepath.Join(dir, "vm.toml")) != vmText {
				t.Fatal(err)
			}
		})
	}
}
