package macosdriver

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

var _ driver.SnapshotDriver = (*ReimsMacOSDriver)(nil)
var _ driver.DiskDriver = (*ReimsMacOSDriver)(nil)

func sortSnapshotsDesc(out []driver.DiskSnapshot) []driver.DiskSnapshot {
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (d *ReimsMacOSDriver) ListSnapshots(ctx context.Context, name string) ([]driver.DiskSnapshot, error) {
	if d.fyRun {
		dir, err := d.vmDir(name)
		if err != nil {
			return nil, err
		}
		cur, _, err := d.fyDetail(name, dir)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(filepath.Ext(cur.DiskPath()), ".qcow2") {
			return nil, nil
		}
		active, err := d.fyRuntime()
		if err != nil {
			return nil, err
		}
		snaps, err := (fyrun.ImgClient{Exe: active.ControlPath()}).ListSnapshots(ctx, cur.DiskPath())
		return sortSnapshotsDesc(snaps), err
	}
	c, active, err := d.startClient()
	if err != nil {
		return nil, err
	}
	det, err := c.Show(ctx, name)
	if err != nil {
		return nil, err
	}
	diskPath := det.DiskPath()
	if diskPath == "" || reims.IsWindowsRawDevicePath(diskPath) || !strings.EqualFold(filepath.Ext(diskPath), ".qcow2") {
		return nil, nil
	}
	cfg := d.getConfig()
	snaps, err := reims.ListDiskSnapshots(ctx, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), diskPath)
	if err != nil {
		return nil, err
	}
	out := make([]driver.DiskSnapshot, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, driver.DiskSnapshot{ID: snap.ID, Name: snap.Name, CreatedAt: snap.CreatedAt, VMStateBytes: snap.VMStateBytes})
	}
	return sortSnapshotsDesc(out), nil
}

func (d *ReimsMacOSDriver) lockStoppedDiskForWrite(
	ctx context.Context,
	name, runningVerb, suspendCode, rawErr string,
	requireQCOW2 bool,
) (det reims.VMDetail, active rt.Installed, diskPath string, release func(), err error) {
	if d.fyRun {
		det, release, err = d.lockFyWrite(ctx, name, requireQCOW2)
		if err != nil {
			return
		}
		diskPath = det.DiskPath()
		active, err = d.fyRuntime()
		if err != nil {
			release()
		}
		return
	}
	c, active, err := d.startClient()
	if err != nil {
		return det, active, "", nil, err
	}
	det, releaseVM, err := startprep.LockVM(ctx, c, name)
	if err != nil {
		return det, active, "", nil, err
	}
	if c.IsRunning(ctx, det) {
		releaseVM()
		return det, active, "", nil, fmt.Errorf("stop %s before %s", name, runningVerb)
	}
	if reims.HasSuspendState(det.Directory) {
		releaseVM()
		return det, active, "", nil, i18n.NewCodedError(c.Locale, suspendCode, "err.suspend.action_blocked", i18n.Vars{"name": name}, nil)
	}
	diskPath = det.DiskPath()
	if diskPath == "" {
		releaseVM()
		return det, active, "", nil, fmt.Errorf("VM %s has no disk path", name)
	}
	if reims.IsWindowsRawDevicePath(diskPath) || (requireQCOW2 && !strings.EqualFold(filepath.Ext(diskPath), ".qcow2")) {
		releaseVM()
		return det, active, "", nil, fmt.Errorf("%s", rawErr)
	}
	releaseDisk, err := c.LockDiskForWrite(ctx, name, diskPath)
	if err != nil {
		releaseVM()
		return det, active, "", nil, err
	}
	return det, active, diskPath, func() {
		releaseDisk()
		releaseVM()
	}, nil
}

func (d *ReimsMacOSDriver) RunSnapshot(ctx context.Context, name, operation, snapName string, stdout, stderr io.Writer) error {
	clean, err := driver.ValidateSnapshotName(snapName)
	if err != nil {
		return err
	}
	flag, ok := map[string]string{"create": "-c", "restore": "-a", "delete": "-d"}[operation]
	if !ok {
		return fmt.Errorf("unknown snapshot operation %q", operation)
	}
	_, active, diskPath, release, err := d.lockStoppedDiskForWrite(
		ctx, name, "changing restore points", "E_SNAPSHOT_VM_SUSPENDED", "restore points require a qcow2 disk", true,
	)
	if err != nil {
		return err
	}
	defer release()
	cfg := d.getConfig()
	if d.fyRun {
		return (fyrun.ImgClient{Exe: active.ControlPath()}).RunSnapshot(ctx, operation, clean, diskPath)
	}
	return reims.RunDiskSnapshot(ctx, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), flag, clean, diskPath)
}

func (d *ReimsMacOSDriver) ResizeDisk(ctx context.Context, name, newSize string, stdout, stderr io.Writer) (driver.DiskResizeResult, error) {
	_, active, diskPath, release, err := d.lockStoppedDiskForWrite(
		ctx, name, "resizing its disk", "E_RESIZE_VM_SUSPENDED", "raw disk partitions cannot be resized here", false,
	)
	if err != nil {
		return driver.DiskResizeResult{}, err
	}
	defer release()
	cfg := d.getConfig()
	if d.fyRun {
		return resizeFyDisk(ctx, fyrun.ImgClient{Exe: active.ControlPath()}, diskPath, newSize)
	}
	res, err := reims.ResizeDisk(ctx, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), diskPath, newSize, stdout, stderr)
	if err != nil {
		return driver.DiskResizeResult{}, err
	}
	return driver.DiskResizeResult{Path: res.Path, OldVirtualBytes: res.OldVirtualBytes, NewVirtualBytes: res.NewVirtualBytes, GuestExpandCmd: res.GuestExpandCmd}, nil
}

func (d *ReimsMacOSDriver) CompactDisk(ctx context.Context, name string, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	return d.compactDiskWithOptions(ctx, name, reims.CompactDiskOptions{}, stdout, stderr)
}

func (d *ReimsMacOSDriver) OptimizeDisk(ctx context.Context, name string, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	return d.compactDiskWithOptions(ctx, name, reims.CompactDiskOptions{EnableExtendedL2: true}, stdout, stderr)
}

func (d *ReimsMacOSDriver) compactDiskWithOptions(ctx context.Context, name string, opts reims.CompactDiskOptions, stdout, stderr io.Writer) (driver.DiskCompactResult, error) {
	_, active, diskPath, release, err := d.lockStoppedDiskForWrite(
		ctx, name, "rewriting its disk", "E_COMPACT_VM_SUSPENDED", "raw disk partitions cannot be compacted", false,
	)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	defer release()
	cfg := d.getConfig()
	if d.fyRun {
		return compactFyDisk(ctx, fyrun.ImgClient{Exe: active.ControlPath()}, diskPath, opts)
	}
	res, err := reims.CompactDisk(ctx, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), diskPath, opts, stdout, stderr)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	return driver.DiskCompactResult{
		ExtendedL2Enabled: res.ExtendedL2Enabled,
		Path:              res.Path,
		BeforeBytes:       res.BeforeBytes,
		AfterBytes:        res.AfterBytes,
		ReclaimedBytes:    res.ReclaimedBytes,
	}, nil
}

// Reuse the existing cross-process path/file-ID locks and backing-chain
// checks. LockDiskForWrite only reads registry and QCOW2 headers locally.
func (d *ReimsMacOSDriver) lockFyDisk(ctx context.Context, det reims.VMDetail) (func(), error) {
	cfg := d.getConfig()
	release, err := reims.NewClient(&cfg, rt.Installed{}).LockDiskForWrite(ctx, det.Name, det.DiskPath())
	if err != nil {
		return nil, err
	}
	if err = d.checkFyDiskOwner(det.Name, det.DiskPath()); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// An in-place import can point at a disk registered under a different
// VM name. A per-VM process guard alone cannot protect that disk.
func (d *ReimsMacOSDriver) checkFyDiskOwner(name, path string) error {
	entries, err := d.store().ListRegistered()
	if err != nil {
		return err
	}
	info, _ := os.Stat(path)
	for _, e := range entries {
		if e.Name == name {
			continue
		}
		doc, err := registry.ReadVMConfig(e.Dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		other := resolveVMFilePath(e.Dir, fyString(doc["disk"]))
		if other == "" || reims.IsWindowsRawDevicePath(other) {
			continue
		}
		st, _ := os.Stat(other)
		if strings.EqualFold(filepath.Clean(path), filepath.Clean(other)) || info != nil && st != nil && os.SameFile(info, st) {
			return fmt.Errorf("disk is already registered to %s", e.Name)
		}
	}
	return nil
}

func (d *ReimsMacOSDriver) lockFyWrite(ctx context.Context, name string, qcow bool) (reims.VMDetail, func(), error) {
	det, release, err := d.lockFyVM(ctx, name, true)
	if err != nil {
		return det, nil, err
	}
	path := det.DiskPath()
	if det.Disk == "" || reims.IsWindowsRawDevicePath(path) || (qcow && !strings.EqualFold(filepath.Ext(path), ".qcow2")) {
		release()
		return det, nil, fmt.Errorf("unsupported FyRun disk %q", path)
	}
	unlock, err := d.lockFyDisk(ctx, det)
	if err != nil {
		release()
		return det, nil, err
	}
	return det, func() { unlock(); release() }, nil
}

func checkedFyDisk(ctx context.Context, img fyrun.ImgClient, path string) (fyrun.ImageInfo, error) {
	info, err := img.Info(ctx, path)
	if err != nil {
		return info, err
	}
	if info.VirtualSize == 0 || (info.Format != "qcow2" && info.Format != "raw") {
		return info, fmt.Errorf("unsupported FyRun disk %s", path)
	}
	check, err := img.Check(ctx, path)
	if err != nil {
		return info, err
	}
	if !check.Valid || len(check.Errors) != 0 {
		return info, fmt.Errorf("FyRun disk check failed for %s: %v", path, check.Errors)
	}
	return info, nil
}

func resizeFyDisk(ctx context.Context, img fyrun.ImgClient, path, size string) (driver.DiskResizeResult, error) {
	res := driver.DiskResizeResult{Path: path, GuestExpandCmd: reims.GuestAPFSExpandCommand}
	info, err := checkedFyDisk(ctx, img, path)
	if err != nil {
		return res, err
	}
	res.OldVirtualBytes = info.VirtualSize
	target, arg, err := reims.ParseResizeTarget(info.VirtualSize, size)
	if err != nil {
		return res, err
	}
	if err := img.Resize(ctx, path, arg); err != nil {
		return res, err
	}
	after, err := img.Info(ctx, path)
	if err != nil {
		return res, err
	}
	res.NewVirtualBytes = after.VirtualSize
	if after.VirtualSize != target {
		return res, fmt.Errorf("FyRun resized disk to %d bytes, expected %d", after.VirtualSize, target)
	}
	return res, nil
}

func compactFyDisk(ctx context.Context, img fyrun.ImgClient, path string, opts reims.CompactDiskOptions) (driver.DiskCompactResult, error) {
	res := driver.DiskCompactResult{Path: path}
	if opts.EnableExtendedL2 {
		return res, fmt.Errorf("FyRun img compact cannot enable extended L2")
	}
	info, err := checkedFyDisk(ctx, img, path)
	if err != nil {
		return res, err
	}
	if info.Format != "qcow2" {
		return res, fmt.Errorf("FyRun compact requires QCOW2")
	}
	if err := img.Compact(ctx, path); err != nil {
		return res, err
	}
	after, err := checkedFyDisk(ctx, img, path)
	if err != nil {
		return res, err
	}
	if after.VirtualSize != info.VirtualSize {
		return res, fmt.Errorf("FyRun compact changed virtual disk capacity")
	}
	res.BeforeBytes, res.AfterBytes = info.FileSize, after.FileSize
	if res.BeforeBytes > res.AfterBytes {
		res.ReclaimedBytes = res.BeforeBytes - res.AfterBytes
	}
	return res, nil
}
