package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func TestGUICreateTargetExcludesConcurrentCreate(t *testing.T) {
	dir := reims.ResolveCreateTargetDir(t.TempDir(), reims.CreateOpts{Name: "new-mac"})
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("lock changed target: %v", err)
	}
	other, err := os.OpenFile(filepath.Join(filepath.Dir(dir)+".create-locks", "new-mac.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if ok, err := filelock.TryLock(other); err != nil || ok {
		t.Fatalf("CLI lock acquired while GUI holds it: %v, %v", ok, err)
	}
	if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); !errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("contending GUI create = %v", err)
	}
}

func TestGUICreateKeepsStandaloneCreateAndExistingFiles(t *testing.T) {
	dir := t.TempDir()
	lock, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, file := range []string{".reims-ctl-creating", "disk.qcow2"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("live"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := vmsvc.CheckCreateTarget(dir); err == nil {
		t.Fatal("ignored standalone create started during installer download")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := vmsvc.LockCreateTarget(dir, reims.ErrVMOperationBusy); err == nil || errors.Is(err, reims.ErrVMOperationBusy) {
		t.Fatalf("unlocked unfinished directory = %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "disk.qcow2")); err != nil || string(raw) != "live" {
		t.Fatalf("disk changed: %q, %v", raw, err)
	}
}
