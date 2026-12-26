package macosdriver

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func TestDriverColdStartHeadlessSkipsWindowDisplayPrep(t *testing.T) {
	t.Setenv("REIMS_TEST_CTL_START_HELP", "Usage: reims-ctl start [OPTIONS] <NAME>\n  --headless  Open no window for this start")
	d, dir, commands := newColdDisplayDriver(t, "3840x2160", "reims-vgpu")
	if _, err := vmstart.SaveVMDisplay(dir, vmstart.VMDisplayConfig{AutoResolution: true, LockAspectRatio: true}); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	ctx := vmstart.WithHeadless(t.Context())
	req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm"), Stdout: &log}
	res, err := d.startWithHost(ctx, req, coldDisplayHost)
	if err != nil {
		t.Fatalf("headless start failed: %v", err)
	}
	if res.NativeWindowAspectLock {
		t.Fatal("headless start must not enable native window aspect lock")
	}
	want := "start --headless normal-vm fixed=\n"
	if got := commands(); got != want {
		t.Fatalf("reims-ctl = %q, want %q", got, want)
	}
}

func TestDriverColdStartHeadlessUnsupportedRuntime(t *testing.T) {
	t.Setenv("REIMS_TEST_CTL_START_HELP", "Usage: reims-ctl start <NAME>")
	d, _, commands := newColdDisplayDriver(t, "3840x2160", "reims-vgpu")
	// Touch the fake reims-ctl binary so the mtime-keyed probe cache does not reuse
	// the previous test's cached result.
	cfg := d.getConfig()
	ctlPath := filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime, "bin", "reims-ctl.exe")
	if _, err := os.Stat(ctlPath); os.IsNotExist(err) {
		ctlPath = filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime, "bin", "reims-ctl")
	}
	future := os.FileInfo(nil)
	if info, err := os.Stat(ctlPath); err == nil {
		future = info
		_ = os.Chtimes(ctlPath, info.ModTime().Add(2e9), info.ModTime().Add(2e9))
	}
	_ = future

	ctx := vmstart.WithHeadless(t.Context())
	req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
	_, err := d.startWithHost(ctx, req, coldDisplayHost)
	if err == nil {
		t.Fatal("expected error when runtime does not support --headless")
	}
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_HEADLESS_UNSUPPORTED_RUNTIME" {
		t.Fatalf("err = %v, want E_HEADLESS_UNSUPPORTED_RUNTIME", err)
	}
	if got := commands(); got != "" {
		t.Fatalf("unexpected reims-ctl commands %q before failing", got)
	}
}

func TestDriverListAndShowPropagateHeadlessState(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	cfg := d.getConfig()
	dir := filepath.Join(cfg.DataRoot, "vms", "headless-vm")
	pid := 4242
	data := fakeCtlData{
		List: []reims.VMListItem{{
			Name:     "headless-vm",
			Dir:      dir,
			PID:      &pid,
			State:    "running",
			Headless: true,
		}},
		Show: map[string]string{
			"headless-vm": "state  running headless (pid 4242), with no window: reims-ctl view headless-vm shows its screen\ndirectory  " + dir + "\n",
		},
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.XDGDataDir(), fakeCtlFixture), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	vms, err := d.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 1 || !vms[0].Headless || vms[0].State != "running" {
		t.Fatalf("List() = %+v, want running headless", vms)
	}
	info, err := d.Show(t.Context(), "headless-vm")
	if err != nil {
		t.Fatal(err)
	}
	if !info.Headless || info.State != "running" {
		t.Fatalf("Show() = %+v, want running headless", info)
	}
}
