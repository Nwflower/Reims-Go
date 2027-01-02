package fyrun

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestControlIsOptInAndMediaIsIsolated(t *testing.T) {
	g := &guest{cpus: 8, memory: 8192, disk: "source-disk", oc: "source-oc", code: "code.fd", vars: "source-vars"}
	p := Probe{Graphics: "gpu.dll", ROM: "gpu.rom", Output: "logs", Seconds: 60}
	args := p.bootArgs(g, "root", "scratch")
	for _, v := range []string{g.disk, g.oc, g.vars, "--applesmc-osk", "--applesmc-osk-file", "--control", "--net-mode", "--window"} {
		if slices.Contains(args, v) {
			t.Fatalf("unexpected %q: %q", v, args)
		}
	}
	for flag, want := range map[string]string{
		"--cpus": "8", "--memory-mib": "8192", "--firmware-code": g.code, "--firmware-vars": filepath.Join("scratch", "vars.fd"),
		"--nvme": filepath.Join("scratch", "disk.qcow2"), "--nvme-opencore": filepath.Join("scratch", "opencore.qcow2"), "--backing-root": "root",
		"--screenshot-out": filepath.Join("logs", "frame.png"), "--timeout-secs": "60",
	} {
		idx := slices.Index(args, flag)
		if idx < 0 || idx+1 >= len(args) || args[idx+1] != want {
			t.Fatalf("%s: %q", flag, args)
		}
	}
	help := strings.Join(args, " ")
	if err := checkHelp("run", help, false); err != nil {
		t.Fatal(err)
	}
	if checkHelp("run", help, true) == nil || checkHelp("run", strings.ReplaceAll(help, "--apple-profile", "--apple-profile-extra"), false) == nil {
		t.Fatal("unavailable capability accepted")
	}
	if checkHelp("run", strings.ReplaceAll(help, "--nvme-opencore", "--virtio-blk"), false) == nil {
		t.Fatal("accepted a runtime without the second NVMe slot")
	}
	p.CPUs = 1
	one := p.bootArgs(g, "root", "scratch")
	if one[slices.Index(one, "--cpus")+1] != "1" || g.cpus != 8 {
		t.Fatal("CPU override should apply only to the test launch")
	}
	p.Stdio = true
	if err := checkHelp("run", strings.Join(p.bootArgs(g, "root", "scratch"), " "), true); err != nil {
		t.Fatal(err)
	}
	if checkHelp("img", "create info [--json] --backing", false) == nil {
		t.Fatal("missing backing confinement accepted")
	}
}

func TestLocalFile(t *testing.T) {
	for _, bad := range []string{"", "..", ".", "./vm", "../vm", "a/b", "a\\b", "C:vm", "test,ro", "vm.", "vm "} {
		if localFile(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if !localFile("macos-tahoe") {
		t.Fatal("rejected local name")
	}
}

func TestXNUHandoffRequiresBootloaderMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.log")
	for sample, want := range map[string]bool{
		"BdsDxe: starting Boot0002\r\n":  false,
		"#[EB|B:BOOT]\r\n":               false,
		"#[EB|LOG:HANDOFF TO XNU] _\r\n": true,
	} {
		if err := os.WriteFile(path, []byte(sample), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := xnuHandoff(path); err != nil || got != want {
			t.Fatalf("%q got %t %v", sample, got, err)
		}
	}
}

func TestGuardedGuest(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows read sharing")
	}
	cfg := &config.Config{DataRoot: t.TempDir()}
	dir := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", "tahoe")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const text = `name="tahoe"
profile="q35-x86_64"
cpus=8
memory_mib=8192
disk="disk"
disk_format="qcow2"
extra_args=["-drive","file=do-not-forward"]
[q35]
opencore="oc"
opencore_format="qcow2"
firmware_code="code"
firmware_vars="vars"
disk_controller="nvme"
`
	for _, name := range []string{"disk", "oc", "code", "vars"} {
		write(name, "test")
	}
	write("vm.toml", text)
	g, err := openGuest(cfg, "tahoe")
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer g.close()
		if g.cpus != 8 || g.memory != 8192 {
			t.Fatalf("wrong topology %v", g)
		}
		if f, err := os.OpenFile(g.disk, os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Fatal("source disk writable during probe")
		}
		if release, err := reims.LockVMDirectory(dir); err == nil {
			release()
			t.Fatal("VM operation was not locked")
		}
	}()
	reject := func() {
		t.Helper()
		if g, err := openGuest(cfg, "tahoe"); err == nil {
			g.close()
			t.Fatal("unsafe source accepted")
		}
	}
	write("vm.toml", strings.ReplaceAll(text, "disk=\"disk\"", "disk=\"../escape\""))
	reject()
	write("vm.toml", text)
	write("qemu.pid", "1")
	reject()
	if err := os.Remove(filepath.Join(dir, "qemu.pid")); err != nil {
		t.Fatal(err)
	}
	write("suspend.vmstate", "state")
	write("suspend.json", "{}")
	reject()
}
