package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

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
