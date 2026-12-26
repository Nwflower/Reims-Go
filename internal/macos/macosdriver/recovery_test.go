package macosdriver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

func TestShouldEnableNetworkAfterInstallPreservesBridgeAndCustom(t *testing.T) {
	t.Run("offline off enables NAT", func(t *testing.T) {
		dir := t.TempDir()
		if !shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: dir, Network: false}) {
			t.Fatal("expected offline VM with network=off to enable NAT after install")
		}
	})

	t.Run("already NAT stays untouched", func(t *testing.T) {
		dir := t.TempDir()
		if shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: dir, Network: true}) {
			t.Fatal("expected already-enabled NAT VM not to set network again")
		}
	})

	t.Run("bridged via network record keeps network=false", func(t *testing.T) {
		dir := t.TempDir()
		if err := reims.SaveNetworkRecord(dir, reims.NetworkRecord{Version: 1, Mode: "bridge", UplinkGUID: "{1111}"}); err != nil {
			t.Fatal(err)
		}
		if shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: dir, Network: false}) {
			t.Fatal("finishInstall must NOT turn on built-in NAT for bridged VM")
		}
	})

	t.Run("bridged via legacy extra_args keeps network=false", func(t *testing.T) {
		dir := t.TempDir()
		extra := "-netdev stream,id=reimsbridge0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=12363,reconnect-ms=1000 -device virtio-net-pci,netdev=reimsbridge0,id=net0,mac=02:00:00:00:00:01,addr=0x3"
		if shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: dir, Network: false, ExtraArgs: extra}) {
			t.Fatal("finishInstall must NOT turn on built-in NAT for legacy bridged VM")
		}
	})

	t.Run("custom user netdev keeps network=false", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("[network]\nenabled = false\n"), 0o600)
		extra := "-netdev user,id=net0 -device virtio-net-pci,netdev=net0"
		if shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: dir, Network: false, ExtraArgs: extra}) {
			t.Fatal("finishInstall must NOT overwrite custom network topology")
		}
	})
}

func TestDriverListCachesRunningPhaseUntilPIDOrConfigChanges(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	cfg := d.getConfig()
	vmDir := filepath.Join(cfg.DataRoot, "vms", "mac-cache")
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(vmDir, "vm.toml")
	if err := os.WriteFile(tomlPath, []byte("name = \"mac-cache\"\ninstaller = \"BaseSystem.dmg\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	showLog := filepath.Join(t.TempDir(), "show.log")
	t.Setenv("REIMS_TEST_SHOW_LOG", showLog)

	writeFixture := func(pid int, showBody string) {
		t.Helper()
		p := pid
		raw, err := json.Marshal(fakeCtlData{
			List: []reims.VMListItem{{Name: "mac-cache", Dir: vmDir, PID: &p, State: "running"}},
			Show: map[string]string{"mac-cache": showBody},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg.XDGDataDir(), fakeCtlFixture), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	showCount := func() int {
		raw, err := os.ReadFile(showLog)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}

	writeFixture(5001, "state  running (pid 5001)\ndirectory  "+vmDir+"\ninstaller  BaseSystem.dmg\n")
	vms, err := d.List(t.Context())
	if err != nil || len(vms) != 1 || vms[0].Phase != driver.PhaseInstaller {
		t.Fatalf("first List() = %+v, %v, want installer", vms, err)
	}
	if got := showCount(); got != 1 {
		t.Fatalf("first List showCount = %d, want 1", got)
	}

	// Second poll with identical PID and vm.toml must hit the phase cache.
	vms, err = d.List(t.Context())
	if err != nil || len(vms) != 1 || vms[0].Phase != driver.PhaseInstaller {
		t.Fatalf("cached List() = %+v, %v, want installer", vms, err)
	}
	if got := showCount(); got != 1 {
		t.Fatalf("cached List showCount = %d, want 1", got)
	}

	// Mutating vm.toml (e.g. after finish_install ejects installer) invalidates the cache.
	writeFixture(5001, "state  running (pid 5001)\ndirectory  "+vmDir+"\n")
	if err := os.WriteFile(tomlPath, []byte("name = \"mac-cache\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(tomlPath, future, future)
	vms, err = d.List(t.Context())
	if err != nil || len(vms) != 1 || vms[0].Phase != driver.PhaseNormal {
		t.Fatalf("after vm.toml change List() = %+v, %v, want normal", vms, err)
	}
	if got := showCount(); got != 2 {
		t.Fatalf("after vm.toml change showCount = %d, want 2", got)
	}

	// Changing PID invalidates the cache even when vm.toml is untouched.
	writeFixture(5002, "state  running (pid 5002)\ndirectory  "+vmDir+"\n")
	vms, err = d.List(t.Context())
	if err != nil || len(vms) != 1 || vms[0].Phase != driver.PhaseNormal {
		t.Fatalf("after PID change List() = %+v, %v, want normal", vms, err)
	}
	if got := showCount(); got != 3 {
		t.Fatalf("after PID change showCount = %d, want 3", got)
	}

	// Recovery marker takes precedence immediately without calling `reims-ctl show`.
	startprep.WriteRecoveryMarker(vmDir, "on")
	vms, err = d.List(t.Context())
	if err != nil || len(vms) != 1 || vms[0].Phase != driver.PhaseRecovery {
		t.Fatalf("with recovery marker List() = %+v, %v, want recovery", vms, err)
	}
	if got := showCount(); got != 3 {
		t.Fatalf("with recovery marker showCount = %d, want 3", got)
	}
}
