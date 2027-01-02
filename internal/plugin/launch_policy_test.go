package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func launchManifest() Manifest {
	return Manifest{ID: "test.launch", Version: "1.0.0", Name: LocalizedText{EnUS: "Launch"}, Permissions: []string{"vm:intent", PermRawLaunchArgs}}
}

func TestExternalLaunchValues(t *testing.T) {
	for _, tc := range [][2]string{
		{"-netdev", "user,id=n,guestfwd=tcp:10.0.2.1:80-cmd:bad"},
		{"-netdev", "tap,id=n,script=bad"}, {"-netdev", "tap,downscript=bad"}, {"-netdev", "bridge,helper=bad"},
		{"-netdev", "user,id=n,smb=/private"}, {"-netdev", "user,id=n,hostfwd=tcp:0.0.0.0:88-:22"},
		{"-netdev", "user,id=n,hostfwd=tcp:127.0.0.1:99999-:22"},
		{"-device", "virtio-9p-pci"}, {"-device", "usb-tablet,romfile=bad"},
		{"-virtfs", "local,path=/private"}, {"-fsdev", "local,path=/private"},
		{"-drive", "file=/dev/sda"}, {"-audiodev", "wav,path=bad"}, {"-audiodev", "none,id=n,out.path=bad"},
		{"-audiodev", "wav,file=bad"}, {"-chardev", "pipe:bad"}, {"-chardev", "exec:bad"},
		{"-cpu", "host"}, {"-uuid", "bad"}, {"-global", "bad"}, {"-smbios", "type=1"},
		{"-machine", "firmware=bad"}, {"-usb", "bad"}, {"-rtc", "base=utc,script=bad"},
	} {
		for _, tokens := range [][]string{{tc[0], tc[1]}, {tc[0] + "=" + tc[1]}} {
			m := launchManifest()
			m.Contributes.RawLaunchArgs = [][]string{tokens}
			if ValidateManifest(m, "", false) == nil {
				t.Errorf("manifest accepted %q", tokens)
			}
			f := ArgFragment{Tokens: tokens, Builtin: true}
			ledger := &ArgLedger{Owners: map[string][]ArgFragment{m.ID: {f}}}
			res := ReconcileStartIntentsForDriver(strings.Join(tokens, " "), ledger, nil, "", []StartIntent{{PluginID: m.ID, Args: []ArgFragment{f}}})
			if res.ExtraArgs != "" || len(res.Warnings) == 0 {
				t.Errorf("ledger accepted %q: %+v", tokens, res)
			}
		}
	}
}

func TestLaunchScanAndBinding(t *testing.T) {
	m := launchManifest()
	m.Contributes.RawLaunchArgs = [][]string{{"-rtc", "base=utc"}, {"-no-reboot"}, {"-usb"}, {"-display", "none"}}
	dir := t.TempDir()
	scan := func() ScanReport {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		return ScanDirectory(dir, "", ScanOptions{})
	}
	r := scan()
	if r.HardBlocked || !r.NeedsApproval || len(r.Capabilities) == 0 || r.Capabilities[0].Level != PermHigh || !slices.Equal(r.Capabilities[0].Examples, m.rawStrings()) {
		t.Fatalf("scan: %+v", r)
	}
	reg := NewRegistry(nil)
	def := PluginDef{Manifest: m, ApprovedPermissions: m.Permissions, ApprovedRawArgsHash: m.rawHash()}
	if err := reg.Register(def); err != nil {
		t.Fatal(err)
	}
	check := func(tokens []string) error {
		return reg.Hooks().authorizeIntent(&HookRegistration{PluginID: m.ID}, &StartIntent{Args: []ArgFragment{{Tokens: tokens, Builtin: true}}})
	}
	if check([]string{"-rtc", "base=utc"}) != nil || check([]string{"-rtc", "base=localtime"}) == nil || check([]string{"-drive", "file=foo"}) == nil {
		t.Fatal("raw authorization did not bind exact approved values")
	}
	m.Permissions = []string{"vm:intent"}
	if !scan().HardBlocked {
		t.Fatal("medium permission accepted raw args")
	}
	m = launchManifest()
	m.Contributes.RuleHooks = []RuleHook{{Actions: []RuleAction{{Kind: "append_args", Tokens: []string{"-netdev", "user,smb=bad"}}}}}
	if !scan().HardBlocked {
		t.Fatal("forbidden rule passed scan")
	}
}

func TestLoopbackPortIntent(t *testing.T) {
	m := launchManifest()
	m.Permissions = []string{"vm:intent"}
	m.Contributes.PortForwards = []PortForward{{GuestPort: 22, HostPort: 65535}}
	if err := ValidateManifest(m, "", false); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil)
	if err := reg.Register(PluginDef{Manifest: m, Desired: true}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	defer reg.DisposeAll()
	in, err := reg.Hooks().DispatchBeforeStart(context.Background(), BeforeStartPayload{})
	if err != nil || len(in) != 1 {
		t.Fatalf("%v %v", in, err)
	}
	res := ReconcileStartIntentsForDriver("", nil, nil, "", in)
	if !strings.Contains(res.ExtraArgs, "hostfwd=tcp:127.0.0.1:65535-:22") || len(res.Warnings) > 0 {
		t.Fatalf("%+v", res)
	}
	for _, p := range []PortForward{{GuestPort: 0, HostPort: 1}, {GuestPort: 1, HostPort: 65536}, {GuestPort: 1, HostPort: 1, Protocol: "tcp,script=bad"}, {GuestPort: 1, HostPort: 1, HostAddress: "0.0.0.0"}} {
		if err := p.Validate(); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
}
