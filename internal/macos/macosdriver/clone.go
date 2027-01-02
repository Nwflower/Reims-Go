package macosdriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

var _ driver.CloneDriver = (*ReimsMacOSDriver)(nil)

// portInUse reports whether a TCP port is already bound on the loopback
// interface, so a clone picks a forward that will not collide.
func portInUse(port int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return true
	}
	_ = l.Close()
	return false
}

// cloneSSHPort gives a clone a host SSH forward of its own. It skips ports
// already configured on other registered VMs (including powered-off ones) as
// well as ports currently bound on loopback, and returns an error if no port
// is available above sourcePort. A source without forwarding stays without one.
func cloneSSHPort(sourcePort int, reserved map[int]bool, inUse func(int) bool) (int, error) {
	if sourcePort <= 0 {
		return 0, nil
	}
	for port := sourcePort + 1; port <= 65535; port++ {
		if reserved[port] || inUse(port) {
			continue
		}
		return port, nil
	}
	return 0, fmt.Errorf("no free SSH port available above %d", sourcePort)
}

func reservedSSHPorts(ctx context.Context, c *reims.Client, registered []reims.VMListItem, excludeName string) (map[int]bool, error) {
	reserved := make(map[int]bool, len(registered))
	for _, item := range registered {
		if strings.EqualFold(item.Name, excludeName) {
			continue
		}
		det, err := c.Show(ctx, item.Name)
		if err != nil {
			return nil, fmt.Errorf("inspect SSH port of registered VM %q: %w", item.Name, err)
		}
		if det.SSHPort > 0 {
			reserved[det.SSHPort] = true
		}
	}
	return reserved, nil
}

func (d *ReimsMacOSDriver) CloneCoWWithInfo(ctx context.Context, sourceName, cloneName string, stdout, stderr io.Writer) (driver.VMInfo, error) {
	cloneName = strings.TrimSpace(cloneName)
	if err := d.CloneCoW(ctx, sourceName, cloneName, stdout, stderr); err != nil {
		return driver.VMInfo{}, err
	}
	cloned, err := d.Show(ctx, cloneName)
	if err != nil {
		return driver.VMInfo{}, d.cleanupFailedClone(ctx, cloneName, err, stdout, stderr)
	}
	return cloned, nil
}

func (d *ReimsMacOSDriver) cleanupFailedClone(ctx context.Context, cloneName string, cause error, stdout, stderr io.Writer) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if cleanupErr := d.Delete(cleanupCtx, cloneName, false, stdout, stderr); cleanupErr != nil {
		return errors.Join(cause, fmt.Errorf("clean up incomplete clone %q: %w", cloneName, cleanupErr))
	}
	return cause
}

func (d *ReimsMacOSDriver) CloneCoW(ctx context.Context, sourceName, cloneName string, stdout, stderr io.Writer) (resultErr error) {
	if d.fyRun {
		return d.cloneFyRun(ctx, sourceName, strings.TrimSpace(cloneName), stderr)
	}
	c, active, err := d.startClient()
	if err != nil {
		return err
	}
	cfg := d.getConfig()
	cloneName = strings.TrimSpace(cloneName)
	if cloneName == "" {
		return fmt.Errorf("clone name is required")
	}
	if strings.EqualFold(sourceName, cloneName) {
		return fmt.Errorf("clone name must differ from source")
	}
	src, release, err := startprep.LockVM(ctx, c, sourceName)
	if err != nil {
		return err
	}
	defer release()
	if reims.HasSuspendState(src.Directory) {
		return i18n.NewCodedError(c.Locale, "E_VM_CLONE_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": sourceName}, nil)
	}
	if src.HasInstaller {
		return fmt.Errorf("exit recovery mode before cloning %s", sourceName)
	}
	srcDisk := src.DiskPath()
	if srcDisk == "" {
		return fmt.Errorf("VM %s has no disk path", sourceName)
	}
	if reims.IsWindowsRawDevicePath(srcDisk) {
		return fmt.Errorf("cannot derive a CoW clone from a raw disk partition")
	}
	if _, err := os.Stat(srcDisk); err != nil {
		return fmt.Errorf("source disk %s: %w", srcDisk, err)
	}
	rep := host.Inspect(cfg.DataRoot)
	for _, issue := range reims.ValidateCreate(reims.CreateOpts{Name: cloneName, CPUs: max(src.CPUs, 1), Memory: src.Memory}, rep, cfg.Locale) {
		if issue.Field == "name" {
			return fmt.Errorf("invalid clone name %q: %s", cloneName, issue.Message)
		}
	}
	overlayPath, err := c.NewCoWImagePath(cloneName)
	if err != nil {
		return err
	}
	releaseDisks, err := c.LockCoWDisks(ctx, srcDisk, overlayPath)
	if err != nil {
		return err
	}
	cloneRegistered := false
	defer func() {
		releaseDisks()
		if resultErr != nil && cloneRegistered {
			resultErr = d.cleanupFailedClone(ctx, cloneName, resultErr, stdout, stderr)
		}
	}()
	if err := c.CheckCoWCloneSource(ctx, sourceName, srcDisk, cloneName); err != nil {
		return err
	}
	cloneTargetOpts := reims.CreateOpts{Name: cloneName}
	registered, err := c.List(ctx)
	if err != nil {
		return fmt.Errorf("check clone target directory: %w", err)
	}
	if issue := reims.ValidateCreateTargetDir(cfg.XDGDataDir(), cloneTargetOpts, registered, cfg.Locale); issue != nil {
		return errors.New(issue.Message)
	}
	if _, err := os.Lstat(overlayPath); err == nil {
		return fmt.Errorf("clone overlay already exists: %s", overlayPath)
	} else if !os.IsNotExist(err) {
		return err
	}
	var clonePort int
	if src.SSHPort > 0 {
		reserved, err := reservedSSHPorts(ctx, c, registered, sourceName)
		if err != nil {
			return err
		}
		clonePort, err = cloneSSHPort(src.SSHPort, reserved, portInUse)
		if err != nil {
			return err
		}
	}
	env := rt.BuildChildEnv(&cfg, active)
	_, _ = fmt.Fprintf(stdout, "Creating CoW overlay for %s backed by %s...\n", cloneName, filepath.Base(srcDisk))
	if err := reims.CreateCoWOverlay(ctx, active.QemuImgPath(), env, srcDisk, overlayPath, stdout, stderr); err != nil {
		return err
	}
	audio, network, logs := src.Audio, src.Network, src.Logs
	// 克隆默认回到 NAT，不能复用源虚拟机的独立帧端口。
	if src.NetworkMode == "bridge" {
		network = true
	}
	createOpts := reims.CreateOpts{Name: cloneName, SourceMode: "disk", Disk: overlayPath, DiskMode: "in-place", DiskController: src.DiskController, CPUs: src.CPUs, Memory: src.Memory, Graphics: src.Graphics, GPU: src.GPU, Resolution: src.Resolution, Displays: src.Displays, Capture: &src.Capture, Audio: &audio, Network: &network, SSHPort: clonePort, Logs: &logs, Start: false}
	if err := d.prefetchPinnedAssets(ctx, cfg, active, installer.PinnedBootAssets, stderr); err != nil {
		return err
	}
	if err := c.RegisterCoWClone(ctx, createOpts, stdout, stderr); err != nil {
		return err
	}
	cloneRegistered = true
	if postSet, ok := reims.PostCreateSetOptsWithCapture(createOpts, c.AllowsSetCapture()); ok {
		if err := c.Set(ctx, postSet, stdout, stderr); err != nil {
			_, _ = fmt.Fprintf(stdout, "Warning: could not apply clone settings: %v\n", err)
		}
	}
	cloned, err := c.Show(ctx, cloneName)
	if err != nil {
		return err
	}
	if err := driver.WriteOwnerDriver(cloned.Directory, d.ID()); err != nil {
		return err
	}
	display := vmstart.ReadVMDisplay(src.Directory)
	if display.AutoResolution || display.LockAspectRatio {
		if _, err := vmstart.SaveVMDisplay(cloned.Directory, vmstart.VMDisplayConfig{
			AutoResolution: display.AutoResolution, LockAspectRatio: display.LockAspectRatio,
		}); err != nil {
			return err
		}
	}
	if src.GuestLang != "" {
		prep, prepErr := startprep.New(cfg, func(line string) { _, _ = fmt.Fprintln(stdout, line) })
		if prepErr == nil {
			prepErr = prep.ApplyGuestLang(ctx, cloned.Directory, src.GuestLang, false)
		}
		if prepErr != nil {
			_, _ = fmt.Fprintf(stdout, "Warning: could not apply clone language (%s): %v\n", src.GuestLang, prepErr)
		}
	}
	if err := reims.WriteReleaseRecord(cloned.Directory, reims.ReadReleaseRecord(src.Directory)); err != nil {
		_, _ = fmt.Fprintf(stdout, "Warning: could not copy macOS release: %v\n", err)
	}
	if vmstart.HasSavedVMAffinity(src.Directory) {
		if _, err := vmstart.SaveVMAffinity(cloned.Directory, vmstart.ReadVMAffinity(src.Directory), rep.LogicalCPUs); err != nil {
			_, _ = fmt.Fprintf(stdout, "Warning: could not copy CPU affinity setting: %v\n", err)
		}
	}
	_, _ = fmt.Fprintf(stdout, "CoW clone %s ready (backing image %s untouched)\n", cloneName, srcDisk)
	return nil
}

func collectFyReservedSSHPorts(entries []registry.Entry) (map[int]bool, error) {
	reserved := map[int]bool{}
	for _, entry := range entries {
		doc, err := registry.ReadVMConfig(entry.Dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect SSH port of registered VM %q: %w", entry.Name, err)
		}
		if p := fyInt(doc.Table("network")["ssh_port"]); p > 0 {
			reserved[p] = true
		}
	}
	return reserved, nil
}

func (d *ReimsMacOSDriver) cloneFyRun(ctx context.Context, source, name string, log io.Writer) error {
	src, release, err := d.lockFyVM(ctx, source, true)
	if err != nil {
		return err
	}
	release()
	if src.HasInstaller || src.RecoveryMode || startprep.IsRecoveryMarkerActive(src.Directory) {
		return errors.New("finish installation or recovery before cloning")
	}
	if src.Disk == "" || host.IsWindowsRawDevicePath(src.DiskPath()) {
		return errors.New("FyRun cloning requires a disk image")
	}
	entries, err := d.store().ListRegistered()
	if err != nil {
		return err
	}
	reserved, err := collectFyReservedSSHPorts(entries)
	if err != nil {
		return err
	}
	port, err := cloneSSHPort(src.SSHPort, reserved, portInUse)
	if err != nil {
		return err
	}
	network := src.Network || src.NetworkMode == "bridge"
	options := reims.CreateOpts{Name: name, SourceMode: "disk", Disk: src.DiskPath(), CPUs: src.CPUs, Memory: src.Memory, DiskController: src.DiskController,
		DiskCache: src.DiskCache, Graphics: src.Graphics, GPU: src.GPU, Resolution: src.Resolution, Displays: src.Displays, Borderless: &src.Borderless,
		Audio: &src.Audio, Network: &network, Logs: &src.Logs, SSHPort: port, GuestLang: src.GuestLang}
	return d.publishFyVM(ctx, options, source, log)
}

func (d *ReimsMacOSDriver) createFyOverlay(ctx context.Context, img fyrun.ImgClient, stage, source string, o reims.CreateOpts, reg *registry.Registry) (func(), error) {
	src, release, err := d.lockFyVM(ctx, source, true)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			release()
		}
	}()
	if src.DiskPath() != o.Disk || src.HasInstaller || startprep.IsRecoveryMarkerActive(src.Directory) ||
		src.CPUs != o.CPUs || src.Memory != o.Memory || src.DiskController != o.DiskController {
		return nil, errors.New("clone source changed during preparation")
	}
	if o.SSHPort > 0 && reg != nil {
		for _, entry := range reg.VMs {
			if strings.EqualFold(entry.Name, o.Name) {
				continue
			}
			doc, rerr := registry.ReadVMConfig(entry.Dir)
			if errors.Is(rerr, os.ErrNotExist) {
				continue
			}
			if rerr != nil {
				return nil, fmt.Errorf("inspect SSH port of registered VM %q: %w", entry.Name, rerr)
			}
			if fyInt(doc.Table("network")["ssh_port"]) == o.SSHPort {
				return nil, fmt.Errorf("allocated clone SSH port %d is already in use by %s", o.SSHPort, entry.Name)
			}
		}
	}
	cfg := d.getConfig()
	root, err := filepath.Abs(cfg.DataRoot)
	if err != nil {
		return nil, err
	}
	if !insideVMDir(root, o.Disk) {
		return nil, errors.New("FyRun backing disk must be inside the data root")
	}
	if err = d.checkFyDiskOwner(source, o.Disk); err != nil {
		return nil, err
	}
	info, err := checkedFyDisk(ctx, img, o.Disk)
	if err != nil {
		return nil, err
	}
	dst := filepath.Join(stage, "disk.qcow2")
	if err := img.Create(ctx, fyrun.ImgCreateOptions{Path: dst, Size: fmt.Sprint(info.VirtualSize), Format: "qcow2", Backing: o.Disk, BackingRoot: root}); err != nil {
		return nil, err
	}
	overlay, err := checkedFyDisk(ctx, img, dst)
	if err != nil {
		return nil, err
	}
	if overlay.BackingFile == nil || overlay.VirtualSize != info.VirtualSize {
		return nil, errors.New("invalid FyRun overlay")
	}
	if _, err = vmstart.SaveVMDisplay(stage, vmstart.ReadVMDisplay(src.Directory)); err != nil {
		return nil, err
	}
	if err = reims.WriteReleaseRecord(stage, reims.ReadReleaseRecord(src.Directory)); err != nil {
		return nil, err
	}
	if vmstart.HasSavedVMAffinity(src.Directory) {
		if _, err = vmstart.SaveVMAffinity(stage, vmstart.ReadVMAffinity(src.Directory), host.Inspect(root).LogicalCPUs); err != nil {
			return nil, err
		}
	}
	success = true
	return release, nil
}
