package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func TestMain(m *testing.M) {
	// The provision test runs this binary as reims-ctl.
	if dir := os.Getenv("REIMS_TEST_PROVISION_DIR"); dir != "" {
		switch {
		case slices.Equal(os.Args[1:], []string{"show", "mac"}):
			extra := reims.MergeProvisionArgs("-no-reboot", installer.ProvisionImagePath(dir))
			fmt.Printf("Directory  %s\nState  stopped\nExtra args  %s\n", dir, extra)
			os.Exit(0)
		case slices.Equal(os.Args[1:], []string{"set", "--help"}):
			os.Exit(0)
		case slices.Equal(os.Args[1:], []string{"set", "mac", "--extra-args", "-no-reboot"}):
			if _, err := os.Stat(installer.ProvisionImagePath(dir)); os.IsNotExist(err) {
				os.Exit(42)
			}
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func TestVMProvisionClearSetFailure(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	runtimeDir := filepath.Join(cfg.RuntimesDir(), "test")
	ctl := rt.Installed{Dir: runtimeDir}.ControlPath()
	if err := os.MkdirAll(filepath.Dir(ctl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "manifest.json"), []byte(`{"commit":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctl, exe, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("REIMS_TEST_PROVISION_DIR", dir)
	img := installer.ProvisionImagePath(dir)
	if err := os.WriteFile(img, []byte("provision"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdVMMacOSProvision(t.Context(), cfg, cfg.Locale, []string{"mac", "--clear"})
	})
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("clear with failed set: err=%v, stdout=%q", err, out)
	}
	if !strings.Contains(err.Error(), "REIMSPROV") || !strings.Contains(err.Error(), "mac") || strings.Contains(out, "Securely wiped") {
		t.Fatalf("unexpected clear result: err=%v, stdout=%q", err, out)
	}
}

func TestCLICreateRespectsGUILockBeforeTargetExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "custom-mac")
	release, err := filelock.Acquire(t.Context(), dir+".reims-go-create.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	release()
	if !errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("CLI create with occupied target = %v", err)
	}
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); !errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("second CLI create = %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("lock changed target: %v", err)
	}
}

func TestCLICreateUsesSameDefaultLockAsGUI(t *testing.T) {
	root := t.TempDir()
	dir := reims.ResolveCreateTargetDir(root, reims.CreateOpts{Name: "new-mac"})
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	gui, err := os.OpenFile(filepath.Join(root, "reims-ctl", "vms.create-locks", "new-mac.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gui.Close()
	if ok, err := filelock.TryLock(gui); err != nil || ok {
		t.Fatalf("GUI lock acquired during CLI creation: %v, %v", ok, err)
	}
}

func TestCLICreateProtectsNonemptyTarget(t *testing.T) {
	for _, name := range []string{".reims-ctl-creating", "vm.toml", "user-data"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); err == nil {
				t.Fatal("accepted nonempty target")
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "keep" {
				t.Fatalf("file changed: %q, %v", raw, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
			if err != nil {
				t.Fatalf("failed check leaked lock: %v", err)
			}
			defer lock.Close()
		})
	}
}

func TestCLICreateRecordsReleaseExceptForDiskImports(t *testing.T) {
	for _, tc := range []struct{ mode, disk, want string }{
		{"", "", "tahoe"}, {"apple", "", "tahoe"}, {"disk", "existing.img", ""}, {"", "existing.img", ""},
	} {
		target := t.TempDir()
		opts := reims.CreateOpts{MacOS: " tahoe ", SourceMode: tc.mode, Disk: tc.disk}
		creation := macOSCreation(target, opts, false, func(line string) { t.Error(line) })
		dir, err := creation.Record("")
		if err != nil || dir != target || reims.ReadReleaseRecord(dir) != tc.want {
			t.Fatalf("mode=%q disk=%q, dir=%q release=%q err=%v", tc.mode, tc.disk, dir, reims.ReadReleaseRecord(dir), err)
		}
	}
}
