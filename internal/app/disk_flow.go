package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ResizeVMDisk expands a stopped VM's virtual disk via `qemu-img resize` and
// returns the macOS `diskutil` command needed to grow the APFS container inside
// the guest.
func (a *App) ResizeVMDisk(name, newSize string) (reims.DiskResizeResult, error) {
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return reims.DiskResizeResult{}, err
	}
	c := reims.NewClient(&cfgCopy, *active)
	ctx := a.baseCtx()

	d, release, err := vmstart.LockVM(ctx, c, name)
	if err != nil {
		return reims.DiskResizeResult{}, err
	}
	defer release()
	if a.isVMRunning(ctx, c, name, d) {
		return reims.DiskResizeResult{}, fmt.Errorf("stop %s before resizing its disk", name)
	}
	if a.isVMSuspended(d) {
		return reims.DiskResizeResult{}, fmt.Errorf("resume or discard suspend state for %s before resizing its disk", name)
	}
	diskPath := resolveVMDiskPath(d)
	if diskPath == "" {
		return reims.DiskResizeResult{}, fmt.Errorf("VM %s has no disk path", name)
	}

	taskCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, w, finishTask := a.ctlTaskWriterWithCancel("vm-disk-resize", name, cancel)
	a.emitLog(name, fmt.Sprintf("Resizing disk for %s (%s)...", name, strings.TrimSpace(newSize)))

	env := rt.BuildChildEnv(&cfgCopy, *active)
	res, err := reims.ResizeDisk(taskCtx, active.QemuImgPath(), env, diskPath, newSize, w, w)
	if err != nil {
		finishTask(err)
		a.emitLog(name, "Disk resize error: "+err.Error())
		return reims.DiskResizeResult{}, err
	}
	finishTask(nil)
	a.emitLog(name, fmt.Sprintf("Expanded disk for %s: %.0f GB -> %.0f GB (run diskutil inside macOS to expand APFS)",
		name, float64(res.OldVirtualBytes)/float64(1<<30), float64(res.NewVirtualBytes)/float64(1<<30)))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return res, nil
}

// CompactVMDisk rewrites a stopped VM's standalone qcow2 image into a freshly
// compacted sparse qcow2 file to reclaim unused/TRIMmed host disk space.
func (a *App) CompactVMDisk(name string) (reims.DiskCompactResult, error) {
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	active, err := rt.ResolveActive(&cfgCopy)
	if err != nil {
		return reims.DiskCompactResult{}, err
	}
	c := reims.NewClient(&cfgCopy, *active)
	ctx := a.baseCtx()

	d, release, err := vmstart.LockVM(ctx, c, name)
	if err != nil {
		return reims.DiskCompactResult{}, err
	}
	defer release()
	if a.isVMRunning(ctx, c, name, d) {
		return reims.DiskCompactResult{}, fmt.Errorf("stop %s before reclaiming disk space", name)
	}
	if a.isVMSuspended(d) {
		return reims.DiskCompactResult{}, fmt.Errorf("resume or discard suspend state for %s before reclaiming disk space", name)
	}
	diskPath := resolveVMDiskPath(d)
	if diskPath == "" {
		return reims.DiskCompactResult{}, fmt.Errorf("VM %s has no disk path", name)
	}

	taskCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, w, finishTask := a.ctlTaskWriterWithCancel("vm-disk-compact", name, cancel)
	a.emitLog(name, fmt.Sprintf("Compacting qcow2 disk for %s to reclaim unused space...", name))

	env := rt.BuildChildEnv(&cfgCopy, *active)
	res, err := reims.CompactDisk(taskCtx, active.QemuImgPath(), env, diskPath, w, w)
	if err != nil {
		finishTask(err)
		a.emitLog(name, "Disk compact error: "+err.Error())
		return reims.DiskCompactResult{}, err
	}
	finishTask(nil)
	a.emitLog(name, fmt.Sprintf("Compacted disk for %s: %.2f GB -> %.2f GB (reclaimed %.2f GB)",
		name,
		float64(res.BeforeBytes)/float64(1<<30),
		float64(res.AfterBytes)/float64(1<<30),
		float64(res.ReclaimedBytes)/float64(1<<30)))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return res, nil
}
