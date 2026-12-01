package app

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ListSnapshots returns all internal qcow2 restore points for a VM, newest first.
func (a *App) ListSnapshots(name string) ([]reims.DiskSnapshot, error) {
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return nil, err
	}
	d, err := a.GetVMDetail(name)
	if err != nil {
		return nil, err
	}
	diskPath := resolveVMDiskPath(d)
	if diskPath == "" || !strings.EqualFold(filepath.Ext(diskPath), ".qcow2") {
		return nil, nil
	}
	env := rt.BuildChildEnv(&cfgCopy, *active)
	snaps, err := reims.ListDiskSnapshots(a.baseCtx(), active.QemuImgPath(), env, diskPath)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(snaps, func(i, j int) bool {
		return snaps[i].CreatedAt > snaps[j].CreatedAt
	})
	return snaps, nil
}

// CreateSnapshot creates a named offline restore point inside a stopped VM's qcow2 disk.
func (a *App) CreateSnapshot(name, snapName string) error {
	return a.runSnapshotOp(name, "-c", snapName, "Created restore point")
}

// RestoreSnapshot rolls back a stopped VM's qcow2 disk to the named restore point.
func (a *App) RestoreSnapshot(name, snapName string) error {
	return a.runSnapshotOp(name, "-a", snapName, "Restored restore point")
}

// DeleteSnapshot removes a named restore point from a stopped VM's qcow2 disk.
func (a *App) DeleteSnapshot(name, snapName string) error {
	return a.runSnapshotOp(name, "-d", snapName, "Deleted restore point")
}

func (a *App) runSnapshotOp(name, flag, snapName, verb string) error {
	loc := a.locale()
	cleanSnap := strings.TrimSpace(snapName)
	if cleanSnap == "" {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_EMPTY", "err.snapshot.name_empty", nil, nil)
	}
	if len([]rune(cleanSnap)) > 64 {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_TOO_LONG", "err.snapshot.name_too_long", nil, nil)
	}
	if _, err := reims.ValidateSnapshotName(cleanSnap); err != nil {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_INVALID", "err.snapshot.name_invalid", nil, err)
	}

	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return err
	}
	c := reims.NewClient(&cfgCopy, *active)
	ctx := a.baseCtx()

	d, release, err := vmstart.LockVM(ctx, c, name)
	if err != nil {
		return err
	}
	defer release()
	if a.isVMRunning(ctx, c, name, d) {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_VM_RUNNING", "err.snapshot.vm_running", i18n.Vars{"name": name}, nil)
	}
	if a.isVMSuspended(d) {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_VM_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": name}, nil)
	}
	diskPath := resolveVMDiskPath(d)
	if diskPath == "" {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_NO_DISK", "err.clone.no_disk", i18n.Vars{"name": name}, nil)
	}
	if !strings.EqualFold(filepath.Ext(diskPath), ".qcow2") {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_QCOW2_ONLY", "err.snapshot.qcow2_only", nil, nil)
	}
	env := rt.BuildChildEnv(&cfgCopy, *active)
	if err := reims.RunDiskSnapshot(ctx, active.QemuImgPath(), env, flag, cleanSnap, diskPath); err != nil {
		return i18n.NewCodedError(loc, "E_SNAPSHOT_QEMU_IMG", "err.snapshot.qemu_img_failed", i18n.Vars{"snap": cleanSnap}, err)
	}
	a.emitLog(name, fmt.Sprintf("%s %q", verb, cleanSnap))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return nil
}
