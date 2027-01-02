package macosdriver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/pelletier/go-toml/v2"
)

func legacyConfigFixture(t *testing.T) (registry.Store, string, string) {
	t.Helper()
	s := registry.Store{Dir: t.TempDir()}
	dir := t.TempDir()
	raw := `profile='q35-x86_64'
name='test'
cpus=4
memory_mib=6144
disk='disk.qcow2'
disk_format='qcow2'
graphics='reims-vgpu'
logs=false
log_level='debug'
stop_timeout_secs=90
extra_args=['-no-reboot']
[extra_env]
LEGACY_TEST='yes'
[q35]
opencore='opencore.qcow2'
opencore_format='qcow2'
firmware_code='OVMF_CODE.fd'
firmware_vars='OVMF_VARS.fd'
disk_controller='nvme'
disk_cache='default'
[audio]
enabled=true
backend='dsound'
[display]
count=1
resolution='1280x800'
borderless=false
capture=true
[gpu]
select='auto'
[network]
mac='52:54:00:12:34:56'
enabled=true
ssh_port=2222
[usb]
host_id='abcd:1234'
host_name='controller'
host_path='offline'
[wireless]
enabled=true
bus='private'
[input]
trackpad=true
`
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return s, dir, raw
}

func assertLegacyShape(t *testing.T, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "vm.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var c registry.VMConfig
	if err = toml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Table("usb") != nil || c[registry.FyUSB] != nil || c.Table("wireless") != nil || c["log_level"] != nil || c.Table("gpu")["select"] != nil {
		t.Fatalf("incompatible keys: %s", raw)
	}
	if _, ok := c.Table("logs")["enabled"].(bool); !ok || c.Table("logs")["level"] == nil {
		t.Fatalf("missing log fields: %s", raw)
	}
}

func TestLegacyCreateAndSettings(t *testing.T) {
	s := registry.Store{Dir: t.TempDir()}
	dir := t.TempDir()
	doc, err := initialFyConfig(reims.CreateOpts{Name: "test", Memory: "6G", CPUs: 4, DiskController: "nvme", GPU: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateFyRunConfig(t.Context(), dir, doc); err != nil {
		t.Fatal(err)
	}
	assertLegacyShape(t, dir)
	if err = s.UpdateFyRunConfig(t.Context(), dir, func(c registry.VMConfig) error {
		on, off := true, false
		return applyFySettings(c, reims.SetOpts{GPU: "auto", Logs: &off, Wireless: &on, Trackpad: &on, LogLevel: "debug"})
	}); err != nil {
		t.Fatal(err)
	}
	assertLegacyShape(t, dir)
}

func TestFyRunOnlyGPUSelector(t *testing.T) {
	s, dir, _ := legacyConfigFixture(t)
	for _, sel := range []string{"discrete", "C:/Drivers/icd.json", "auto"} {
		if err := s.UpdateFyRunConfig(t.Context(), dir, func(c registry.VMConfig) error { return applyFySettings(c, reims.SetOpts{GPU: sel}) }); err != nil {
			t.Fatal(err)
		}
		assertLegacyShape(t, dir)
		c, err := registry.ReadFyRunConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		if sel == "auto" {
			sel = ""
		}
		if got := fyString(c.Table("gpu")["select"]); got != sel {
			t.Fatal(got, sel)
		}
	}
}

func TestLegacyRepair(t *testing.T) {
	for _, action := range []string{"boot", "save", "rollback"} {
		t.Run(action, func(t *testing.T) {
			s, dir, raw := legacyConfigFixture(t)
			var err error
			switch action {
			case "boot":
				err = registry.RepairFyRunConfigLocked(t.Context(), dir)
			case "save":
				err = s.UpdateFyRunConfig(t.Context(), dir, func(c registry.VMConfig) error { return applyFySettings(c, reims.SetOpts{CPUs: 6}) })
			case "rollback":
				if err = os.WriteFile(filepath.Join(dir, OpenCorePreFyRunBackupName), []byte("original"), 0600); err == nil {
					err = (FyRunMigrator{Store: s}).Rollback(t.Context(), dir)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			assertLegacyShape(t, dir)
			if err = registry.RepairFyRunConfigLocked(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			if b, e := os.ReadFile(filepath.Join(dir, registry.FyRunConfigBackup)); e != nil || string(b) != raw {
				t.Fatal("backup changed", e)
			}
			// Older ctl drops unknown fields, including wireless, when saving.
			if err = s.UpdateVMConfig(t.Context(), dir, func(c registry.VMConfig) error {
				delete(c, "wireless")
				c["usb"] = []any{map[string]any{"id": "unchanged"}}
				c.Table("gpu")["select"] = "10de:2204"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c, err := registry.ReadFyRunConfig(dir)
			if err != nil {
				t.Fatal(err)
			}
			p := ReadFyRunPeripherals(c, dir)
			if !p.Trackpad || !p.Wireless || p.WirelessBus != "private" || p.USBHostID != "abcd:1234" || p.USBHostName != "controller" || p.USBHostPath != "offline" || c.Table("logs")["enabled"] != false || c.Table("logs")["level"] != "debug" {
				t.Fatal(p, c)
			}
			if err = s.UpdateFyRunConfig(t.Context(), dir, func(c registry.VMConfig) error { delete(c, registry.FyUSB); return nil }); err != nil {
				t.Fatal(err)
			}
			c, err = registry.ReadFyRunConfig(dir)
			if err != nil || c.Table("gpu")["select"] != "10de:2204" || c[registry.FyUSB] != nil || len(c["usb"].([]any)) != 1 {
				t.Fatal(c, err)
			}
		})
	}
}

func TestLegacyRepairAbortsBeforeWrite(t *testing.T) {
	_, dir, raw := legacyConfigFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := registry.RepairFyRunConfigLocked(ctx, dir); err == nil {
		t.Fatal("ignored cancellation")
	}
	if err := os.Mkdir(filepath.Join(dir, registry.FyRunConfigBackup), 0700); err != nil {
		t.Fatal(err)
	}
	if err := registry.RepairFyRunConfigLocked(t.Context(), dir); err == nil {
		t.Fatal("unsafe backup")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "vm.toml")); err != nil || string(b) != raw {
		t.Fatal("unexpected write")
	}
}

func TestLegacyCtlParsesFyRun(t *testing.T) {
	ctl := os.Getenv("REIMS_GO_TEST_LEGACY_CTL")
	if ctl == "" {
		t.Skip("set REIMS_GO_TEST_LEGACY_CTL for a real controller")
	}
	s, dir, _ := legacyConfigFixture(t)
	if err := s.RegisterVM(t.Context(), "test", dir); err != nil {
		t.Fatal(err)
	}
	if err := registry.RepairFyRunConfigLocked(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_CTL_CONFIG_DIR", s.Dir)
	t.Setenv("REIMS_CTL_DATA_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cmd := exec.CommandContext(t.Context(), ctl, "show", "test")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "test") {
		t.Fatal(err, string(out))
	}
}
