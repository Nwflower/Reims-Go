package macosdriver

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/vmstart"
	"github.com/klauspost/compress/zstd"
)

var _ driver.CreatePlanProvider = (*ReimsMacOSDriver)(nil)

func (d *ReimsMacOSDriver) CreatePlan(_ context.Context, in driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	input := reims.CreatePlanInput{SourceMode: in.SourceMode, MacOSVersion: in.GuestVersion, Host: in.Host, Locale: i18n.Locale(in.Locale), ExistingNames: in.ExistingNames}
	if !d.fyRun && in.RuntimeCaps != nil {
		input.FixedModeSupported, input.CaptureSupported = in.RuntimeCaps()
	}
	p, err := reims.BuildCreatePlan(input)
	if err != nil {
		return driver.CreatePlanSpec{}, err
	}
	if d.fyRun {
		p.Graphics = "reims-vgpu"
		p.AutoResolution = true
		p.CPUs = min(64, p.CPUs)
	}
	return driver.CreatePlanSpec{
		SourceMode: p.SourceMode, RecommendedName: p.RecommendedName, CPUs: p.CPUs, Memory: p.Memory,
		DiskSize: p.DiskSize, DiskController: p.DiskController, NetworkMode: p.NetworkMode, Network: p.Network,
		Desktop: &driver.DesktopDefaults{
			GuestVersion: p.MacOSVersion, Graphics: p.Graphics, GPU: p.GPU, Resolution: p.Resolution,
			AutoResolution: p.AutoResolution, GuestLang: p.GuestLang, Displays: p.Displays, Borderless: p.Borderless,
			Audio: p.Audio, Logs: p.Logs, SSHPort: p.SSHPort, Capture: p.Capture,
		},
	}, nil
}

func (d *ReimsMacOSDriver) createFyRun(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	var o reims.CreateOpts
	if err := decodeMap(req.Options, &o); err != nil {
		return err
	}
	o.Name = cmp.Or(o.Name, req.Name)
	o.Dir = cmp.Or(o.Dir, req.Dir)
	if err := d.publishFyVM(ctx, o, "", stderr); err != nil {
		return err
	}
	if !o.Start {
		return nil
	}
	_, err := d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(d.ID(), o.Name), Stdout: stdout, Stderr: stderr})
	return err
}

func (d *ReimsMacOSDriver) publishFyVM(ctx context.Context, o reims.CreateOpts, source string, log io.Writer) error {
	cfg := d.getConfig()
	o.CPUs = cmp.Or(o.CPUs, 8)
	o.Memory = cmp.Or(o.Memory, "16G")
	o.DiskSize = cmp.Or(o.DiskSize, "128G")
	o.DiskController = cmp.Or(o.DiskController, "nvme")
	o.Graphics = cmp.Or(o.Graphics, "reims-vgpu")
	if o.CPUs > 64 || o.DiskController != "nvme" || o.PhysicalDiskID != "" || host.IsWindowsRawDevicePath(o.Disk) {
		return errors.New("FyRun requires an NVMe disk image and at most 64 CPUs")
	}
	if o.SourceMode == "offline" {
		o.Offline = true
	}
	if o.MacOS == "" && o.Installer == "" && (o.Offline || o.SourceMode == "apple") {
		o.MacOS = "latest"
	}
	if (o.SourceMode == "disk" && o.Disk == "") || (o.SourceMode == "installer" && o.Installer == "") {
		return errors.New("select an existing source image")
	}
	if issues := reims.ValidateCreate(o, host.Report{}, cfg.Locale); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	active, err := d.fyRuntime()
	if err != nil {
		return err
	}
	img := fyrun.ImgClient{Exe: active.ControlPath()}
	dir := cmp.Or(o.Dir, filepath.Join(registry.DataDir(&cfg), "vms", o.Name))
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	o.Dir = dir
	store := d.store()
	entries, err := store.ListRegistered()
	if err != nil {
		return err
	}
	test := registry.Registry{VMs: entries}
	if err = test.Append(o.Name, dir); err != nil {
		return err
	}
	if issue := reims.ValidateCreateTargetDir(cfg.XDGDataDir(), o, nil, cfg.Locale); issue != nil {
		return errors.New(issue.Message)
	}
	if o.Installer == "" && o.MacOS != "" && o.Disk == "" {
		o.Installer, err = installer.NewClient(&cfg).Prepare(ctx, o.MacOS, o.Offline, log)
		if err != nil {
			return err
		}
	}
	if o.Installer != "" {
		o.Installer, err = filepath.Abs(o.Installer)
		if err != nil {
			return err
		}
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer parent.Close()
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".fyrun-create-*")
	if err != nil {
		return err
	}
	stageName, vmName := filepath.Base(stage), filepath.Base(dir)
	defer parent.RemoveAll(stageName)
	doc, err := initialFyConfig(o)
	if err != nil {
		return err
	}
	if source == "" {
		if err = d.prepareFyDisk(ctx, img, stage, doc, o); err != nil {
			return err
		}
	}
	if err = store.CreateFyRunConfig(ctx, stage, doc); err != nil {
		return err
	}
	if err = d.buildFyOpenCore(ctx, img, stage, "", o.GuestLang, false); err != nil {
		return err
	}
	if err = installFyFirmware(ctx, cfg.XDGCacheDir(), stage); err != nil {
		return err
	}
	if err = driver.WriteOwnerDriver(stage, d.ID()); err != nil {
		return err
	}
	if o.GuestLang != "" {
		if err = opencore.WriteSavedGuestLang(stage, o.GuestLang); err != nil {
			return err
		}
	}
	if o.NetworkMode == "bridge" {
		if err = reims.SaveNetworkRecord(stage, reims.NetworkRecord{Mode: "bridge", UplinkGUID: o.UplinkGUID}); err != nil {
			return err
		}
	}
	if o.AutoResolution != nil {
		if _, err = vmstart.SaveVMAutoResolution(stage, *o.AutoResolution); err != nil {
			return err
		}
	}
	// Build privately, then publish a complete directory under the registry lock.
	// A clone takes its source lock only inside this transaction.
	moved := false
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	err = store.UpdateRegistry(ctx, func(reg *registry.Registry) error {
		if err := reg.Append(o.Name, dir); err != nil {
			return err
		}
		if source == "" && filepath.IsAbs(fyString(doc["disk"])) {
			if err := d.checkFyDiskOwner("", fyString(doc["disk"])); err != nil {
				return err
			}
		}
		if source != "" {
			var err error
			release, err = d.createFyOverlay(ctx, img, stage, source, o, reg)
			if err != nil {
				return err
			}
		}
		if st, e := parent.Lstat(vmName); e == nil {
			if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("unsafe VM destination %s", dir)
			}
			if err := parent.Remove(vmName); err != nil {
				return err
			} // Empty directories only.
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if err := parent.Rename(stageName, vmName); err != nil {
			return err
		}
		moved = true
		return nil
	})
	if err != nil && moved {
		return errors.Join(err, parent.Rename(vmName, stageName))
	}
	return err
}

func initialFyConfig(o reims.CreateOpts) (registry.VMConfig, error) {
	mac := make(net.HardwareAddr, 6)
	if _, err := rand.Read(mac); err != nil {
		return nil, err
	}
	mac[0] = (mac[0] | 2) & 0xfe
	network := !o.Offline
	if o.Network != nil {
		network = *o.Network
	}
	switch o.NetworkMode {
	case "nat":
		network = true
	case "off", "bridge":
		network = false
	}
	q := map[string]any{"opencore": "opencore.qcow2", "opencore_format": "qcow2", "firmware_code": "OVMF_CODE.fd", "firmware_vars": "OVMF_VARS.fd"}
	if o.Installer != "" {
		q["installer"] = o.Installer
	}
	doc := registry.VMConfig{"name": o.Name, "profile": "q35-x86_64", "disk": "disk.qcow2", "disk_format": "qcow2", "q35": q, "network": map[string]any{"enabled": network, "mac": mac.String()}, "audio": map[string]any{"enabled": true}, "logs": map[string]any{"enabled": true, "level": "info"}}
	err := applyFySettings(doc, reims.SetOpts{CPUs: o.CPUs, Memory: o.Memory, DiskController: o.DiskController, DiskCache: o.DiskCache, Graphics: o.Graphics, GPU: o.GPU,
		Resolution: o.Resolution, Displays: max(o.Displays, 1), Borderless: o.Borderless, Capture: o.Capture, Audio: o.Audio, SSHPort: &o.SSHPort, Logs: o.Logs})
	return doc, err
}

func (d *ReimsMacOSDriver) prepareFyDisk(ctx context.Context, img fyrun.ImgClient, dir string, doc registry.VMConfig, o reims.CreateOpts) error {
	path := filepath.Join(dir, "disk.qcow2")
	if o.Disk == "" {
		if err := img.Create(ctx, fyrun.ImgCreateOptions{Path: path, Format: "qcow2", Size: o.DiskSize}); err != nil {
			return err
		}
	} else {
		src, err := filepath.Abs(o.Disk)
		if err != nil {
			return err
		}
		if err := d.checkFyDiskOwner("", src); err != nil {
			return fmt.Errorf("use CloneCoW for a registered VM: %w", err)
		}
		info, err := checkedFyDisk(ctx, img, src)
		if err != nil {
			return err
		}
		switch strings.ToLower(o.DiskMode) {
		case "in-place", "inplace":
			doc["disk"], doc["disk_format"] = src, info.Format
			return nil
		case "link":
			return errors.New("use CloneCoW to create a managed linked disk")
		case "", "copy":
			if err = img.Convert(ctx, fyrun.ImgConvertOptions{Src: src, SrcFormat: info.Format, Dst: path, DstFormat: "qcow2"}); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported disk mode %q", o.DiskMode)
		}
	}
	_, err := checkedFyDisk(ctx, img, path)
	return err
}

// Extract just the x64 firmware and licenses from the verified Arch archive.
func installFyFirmware(ctx context.Context, cacheDir, dir string) error {
	asset := installer.OVMFPackageAsset
	if err := installer.EnsureCachedAsset(ctx, cacheDir, asset, nil, nil); err != nil {
		return err
	}
	cache := installer.OpenCoreAssetCache{XDGCacheDir: cacheDir}
	f, err := os.Open(cache.ArchivePath(asset))
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	files := map[string]string{
		"usr/share/edk2/x64/OVMF_CODE.4m.fd":               "OVMF_CODE.fd",
		"usr/share/edk2/x64/OVMF_VARS.4m.fd":               "OVMF_VARS.fd",
		"usr/share/licenses/edk2-ovmf/License.txt":         "OVMF-License.txt",
		"usr/share/licenses/edk2-ovmf/OvmfPkg.License.txt": "OVMF-OvmfPkg-License.txt",
	}
	r := tar.NewReader(zr)
	for len(files) > 0 {
		h, err := r.Next()
		if err != nil {
			return fmt.Errorf("read pinned x64 OVMF package: %w", err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		dst, ok := files[name]
		if !ok {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size < 1 || h.Size > 16<<20 {
			return fmt.Errorf("invalid OVMF package entry %s", name)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(dir, dst), data, 0600); err != nil {
			return err
		}
		delete(files, name)
	}
	return nil
}
