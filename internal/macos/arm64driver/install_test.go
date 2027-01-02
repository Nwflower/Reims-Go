package arm64driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

func pendingVM(t *testing.T) (*Driver, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("REIMS_ARM64_RESTORE_EXE", writeFakeRestoreWrapper(t))
	d := New(func() config.Config { return config.Config{DataRoot: root} }, driver.ConsoleFrameImages{})
	dir, _ := d.vmDir("fresh")
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		t.Fatal(err)
	}
	if err := writeProfile(dir, Profile{Name: "fresh", MemoryMiB: 8192, ECID: "0x1234", InstallState: &InstallState{NeedsEACS: true, Stage: driver.InstallStageFirstBoot, FullConfig: "full.cpio", Version: "27.2.1"}}); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"isc.pre-eacs", "aux.pre-eacs"} {
		if err := os.WriteFile(windowsVerbatimIfReserved(filepath.Join(dir, marker)), []byte("marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return d, dir
}

func TestInstallRunningOnlyObserves(t *testing.T) {
	d, dir := pendingVM(t)
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	err := d.SuperviseInstall(ctx, "fresh", driver.SuperviseOptions{PollInterval: time.Millisecond, LivePID: func(string) (int, error) { return 17, nil }, StartNext: func(context.Context) error { t.Error("duplicate start"); return errors.New("already running") }})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("watch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".fake-eacs-calls")); !os.IsNotExist(err) {
		t.Fatal("finish-eacs ran against a live guest")
	}
}

func TestInstallHonorsVMLockAndUnknownRuntime(t *testing.T) {
	for _, kind := range []string{"locked", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			d, dir := pendingVM(t)
			if kind == "locked" {
				release, err := d.lockVM(t.Context(), dir)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			} else if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			if err := d.SuperviseInstall(ctx, "fresh", driver.SuperviseOptions{}); err == nil {
				t.Error("expected blocked supervision")
			}
			if _, err := os.Stat(filepath.Join(dir, ".fake-eacs-calls")); !os.IsNotExist(err) {
				t.Fatal("finish-eacs ran without verified stop and lock")
			}
		})
	}
}

type rebootProc struct {
	*fakeManagedProc
	dir string
}

func (p rebootProc) Wait() (int, error) {
	_ = os.Remove(filepath.Join(p.dir, "fyrun.state.json"))
	return fyrun.ExitCodeReboot, nil
}

func TestInstallRebootReloadsAndPromotes(t *testing.T) {
	d, dir := pendingVM(t)
	original, _ := os.Stat(dir)
	proc := rebootProc{newFakeManagedProc(), dir}
	proc.state = fyrun.RuntimeState{PID: os.Getpid()}
	raw, _ := json.Marshal(proc.state)
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".fake-eacs-calls"), []byte("xx"), 0600); err != nil {
		t.Fatal(err)
	}
	checked := false
	d.waitRebootMemory = func(ctx context.Context, mib int) {
		checked = true
		if mib <= 0 {
			t.Fatal("missing memory size")
		}
	}
	ctx, h := d.registerSupervisor(dir)
	d.supervise(ctx, h, dir, original, false, nil, proc)
	if !checked {
		t.Error("reboot did not recheck commit memory")
	}
	p, err := readProfile(dir)
	if err != nil || p.ConfigBlob != "full.cpio"+ambrosiaConfigLoad || p.InstallState.NeedsEACS {
		t.Fatalf("reboot reused stale profile: %+v %v", p, err)
	}
}

func TestInstallExplicitStopPersistsAcrossClients(t *testing.T) {
	for _, force := range []bool{false, true} {
		d, dir := pendingVM(t)
		if err := d.Stop(t.Context(), "fresh", force, nil, nil); err != nil {
			t.Fatal(err)
		}
		other := New(d.getConfig, d.images)
		if yes, err := other.NeedsAutoContinue("fresh"); err != nil || yes {
			t.Errorf("automatic restart after stop (force=%t): %t %v", force, yes, err)
		}
		if err := other.SuperviseInstall(t.Context(), "fresh", driver.SuperviseOptions{}); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".fake-eacs-calls")); !os.IsNotExist(err) {
			t.Fatal("stopped guest modified")
		}
	}
}

func TestInstallSecondWatcherAndDelete(t *testing.T) {
	d, dir := pendingVM(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- d.SuperviseInstall(ctx, "fresh", driver.SuperviseOptions{LivePID: func(string) (int, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			return 42, nil
		}, StartNext: func(context.Context) error { return nil }, PollInterval: time.Millisecond})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no observer")
	}
	other := New(d.getConfig, d.images)
	if err := other.SuperviseInstall(t.Context(), "fresh", driver.SuperviseOptions{}); !errors.Is(err, driver.ErrAlreadySupervised) {
		t.Fatalf("second watcher: %v", err)
	}
	if err := other.Delete(t.Context(), "fresh", false, nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watcher outlived deleted directory", dir)
	}
}

func TestInstallAttachesToRunningDesktop(t *testing.T) {
	d, dir := pendingVM(t)
	_ = os.Remove(filepath.Join(dir, "isc.pre-eacs"))
	p, _ := readProfile(dir)
	promotePostEACSConfig(&p)
	if err := writeProfile(dir, p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logs", "fyrun-serial.log"), []byte("ReimsGraphics: present 1 shown, status 0"), 0600); err != nil {
		t.Fatal(err)
	}
	err := d.SuperviseInstall(t.Context(), "fresh", driver.SuperviseOptions{LivePID: func(string) (int, error) { return 123, nil }, StartNext: func(context.Context) error { return errors.New("duplicate start") }})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := d.Show(t.Context(), "fresh")
	if err != nil || vm.GuestOS.Version != "27.2.1" || vm.Phase != driver.PhaseNormal {
		t.Fatalf("after first frame: %+v %v", vm, err)
	}
}

func TestDesktopFrameReadyWithBufferedSerial(t *testing.T) {
	_, dir := pendingVM(t)
	for _, tc := range []struct {
		log   string
		ready bool
	}{
		{"[fyrun] ARM64 old\nrt-presents 12\n[fyrun] ARM64 new\nrt-d3d11-plane-submissions 622, rt-presents 0", false},
		{"[fyrun] ARM64 new\nreims-vgpu: counts: rt-presents 384, rt-submit-barriers 13746", true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "logs", "fyrun.log"), []byte(tc.log), 0600); err != nil {
			t.Fatal(err)
		}
		if desktopFrameReady(dir) != tc.ready {
			t.Errorf("wrong frame state for %s", tc.log)
		}
	}
}

func TestInstallAutoRestartRechecksStopAndDeletion(t *testing.T) {
	d, dir := pendingVM(t)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !sameVM(dir, info) {
		t.Fatal("bad fixture")
	}
	ctx := context.WithValue(t.Context(), continuationKey{}, info)
	if err := d.ForceStop(t.Context(), "fresh", 0); err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		_, err := d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(DriverID, "fresh")})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued start: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".fake-eacs-calls")); !os.IsNotExist(err) {
			t.Fatal("stale start touched disk")
		}
	}
	start()
	if runtime.GOOS != "windows" {
		// Keep the old inode in use, or the new folder may be given the same one.
		old, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()
	}
	if err := d.Delete(t.Context(), "fresh", false, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		t.Fatal(err)
	}
	start()
}

func TestInstallFailureVisibleInVMInfo(t *testing.T) {
	d, dir := pendingVM(t)
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	err := d.SuperviseInstall(t.Context(), "fresh", driver.SuperviseOptions{})
	if err == nil {
		t.Fatal("invalid state permitted a boot")
	}
	info, readErr := d.Show(t.Context(), "fresh")
	if readErr != nil || info.DriverData["install_error"] != err.Error() {
		t.Fatalf("lost reason: %v, %v", info.DriverData, readErr)
	}
}
