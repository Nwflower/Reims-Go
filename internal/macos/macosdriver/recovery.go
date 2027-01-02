package macosdriver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/diskfs"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

type cachedMacOSPhase struct {
	pid          int
	tomlModTime  time.Time
	tomlSize     int64
	hasInstaller bool
}

// resolveRunningPhase avoids spawning `reims-ctl show` on every inventory poll
// when `reims-ctl list --json` omits phase: recovery markers are checked on
// every call, and the installer-attachment probe from `show` is cached per
// running VM directory until its PID or vm.toml stat changes.
func (d *ReimsMacOSDriver) resolveRunningPhase(ctx context.Context, c *reims.Client, it reims.VMListItem) string {
	if startprep.IsRecoveryMarkerActive(it.Dir) {
		return driver.PhaseRecovery
	}
	if it.Phase != "" {
		return it.Phase
	}
	pid := 0
	if it.PID != nil {
		pid = *it.PID
	}
	var tomlInfo os.FileInfo
	if pid > 0 && it.Dir != "" {
		if info, err := os.Stat(filepath.Join(it.Dir, "vm.toml")); err == nil && !info.IsDir() {
			tomlInfo = info
			d.phaseMu.Lock()
			entry, ok := d.phaseCache[it.Dir]
			d.phaseMu.Unlock()
			if ok && entry.pid == pid && entry.tomlSize == info.Size() && entry.tomlModTime.Equal(info.ModTime()) {
				if entry.hasInstaller {
					return driver.PhaseInstaller
				}
				return driver.PhaseNormal
			}
		}
	}
	det, err := c.Show(ctx, it.Name)
	if err != nil {
		return ""
	}
	if tomlInfo != nil {
		d.phaseMu.Lock()
		if d.phaseCache == nil {
			d.phaseCache = make(map[string]cachedMacOSPhase)
		}
		d.phaseCache[it.Dir] = cachedMacOSPhase{
			pid:          pid,
			tomlModTime:  tomlInfo.ModTime(),
			tomlSize:     tomlInfo.Size(),
			hasInstaller: det.HasInstaller,
		}
		d.phaseMu.Unlock()
	}
	return macOSPhase(det)
}

func (d *ReimsMacOSDriver) prunePhaseCache(runningDirs map[string]struct{}) {
	d.phaseMu.Lock()
	for dir := range d.phaseCache {
		if _, ok := runningDirs[dir]; !ok {
			delete(d.phaseCache, dir)
		}
	}
	d.phaseMu.Unlock()
}

func (d *ReimsMacOSDriver) invalidatePhaseCache(dir string) {
	if dir == "" {
		return
	}
	d.phaseMu.Lock()
	delete(d.phaseCache, dir)
	d.phaseMu.Unlock()
}

func (d *ReimsMacOSDriver) enterRecovery(ctx context.Context, name string) (map[string]any, error) {
	c, active, err := d.startClient()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	running := det.State == "running"
	if running {
		scheduled := startprep.ReadRecoveryMarker(det.Directory) != "on"
		if scheduled {
			startprep.WriteRecoveryMarker(det.Directory, "want")
		}
		return map[string]any{"running": true, "scheduled": scheduled}, nil
	}
	if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedOpenCoreAssets, nil); err != nil {
		return nil, err
	}
	if err := c.UpdateOpenCore(ctx, name, true, io.Discard, io.Discard); err != nil {
		return nil, err
	}
	startprep.WriteRecoveryMarker(det.Directory, "on")
	if err := d.replayGuestLang(ctx, det.Directory); err != nil {
		return nil, err
	}
	return map[string]any{"running": false}, nil
}

func (d *ReimsMacOSDriver) finishInstall(ctx context.Context, name string) (map[string]any, error) {
	c, active, err := d.startClient()
	if err != nil {
		return nil, err
	}
	det, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	if det.HasInstaller {
		if err := c.Eject(ctx, name, io.Discard, io.Discard); err != nil {
			return nil, err
		}
	}
	stripped := reims.StripProvisionArgs(reims.StripOfflineHelperArgs(det.ExtraArgs))
	setOpts := reims.SetOpts{Name: name}
	needSet, upgradedNVMe := false, false
	if shouldEnableNetworkAfterInstall(det) {
		on := true
		setOpts.Network = &on
		needSet = true
	}
	if det.HasInstaller && strings.EqualFold(det.DiskController, "ahci") {
		setOpts.DiskController = "nvme"
		needSet, upgradedNVMe = true, true
	}
	if stripped != det.ExtraArgs {
		setOpts.ExtraArgs = &stripped
		needSet = true
	}
	if needSet {
		if err := c.Set(ctx, setOpts, io.Discard, io.Discard); err != nil {
			return nil, err
		}
	}
	// Securely wipe REIMSPROV now; if VM is still running and holds a Windows
	// file handle, SecureRemoveProvisionImage records a pending-wipe marker so
	// prepareOfflineHelper finishes the wipe on the next cold start without
	// ever re-attaching the credential image.
	wipeErr := installer.SecureRemoveProvisionImage(det.Directory)
	running := det.State == "running"
	marker := startprep.ReadRecoveryMarker(det.Directory)
	recoveryPending := running && marker == "on"
	if running {
		switch marker {
		case "want":
			startprep.WriteRecoveryMarker(det.Directory, "")
		case "on":
			startprep.WriteRecoveryMarker(det.Directory, "restore")
		}
	} else {
		if marker == "on" || marker == "restore" {
			if err := d.prefetchPinnedAssets(ctx, d.getConfig(), active, installer.PinnedOpenCoreAssets, nil); err != nil {
				return nil, err
			}
			if err := c.UpdateOpenCore(ctx, name, false, io.Discard, io.Discard); err != nil {
				return nil, fmt.Errorf("restore OpenCore direct boot: %w", err)
			}
			startprep.WriteRecoveryMarker(det.Directory, "")
			if err := d.replayGuestLang(ctx, det.Directory); err != nil {
				return nil, err
			}
		} else if marker != "" {
			startprep.WriteRecoveryMarker(det.Directory, "")
		}
	}
	res := map[string]any{
		"running": running, "upgraded_nvme": upgradedNVMe,
		"installer_ejected": det.HasInstaller, "network_enabled": setOpts.Network != nil,
		"disk_controller_from": det.DiskController, "recovery_pending": recoveryPending,
		"helper_stripped": stripped != det.ExtraArgs,
		"provision_wiped": wipeErr == nil,
	}
	if wipeErr != nil {
		res["provision_wipe_error"] = wipeErr.Error()
	}
	d.invalidatePhaseCache(det.Directory)
	return res, nil
}

func shouldEnableNetworkAfterInstall(det reims.VMDetail) bool {
	if det.Network {
		return false
	}
	rec, _ := reims.ReadNetworkRecord(det.Directory)
	mode := reims.EffectiveNetworkMode(det.Network, det.ExtraArgs, rec)
	return mode != "bridge" && mode != "custom"
}

func (d *ReimsMacOSDriver) replayGuestLang(ctx context.Context, vmDir string) error {
	prep, err := startprep.New(d.getConfig(), func(string) {})
	if err != nil {
		return err
	}
	prep.ReplayGuestLang(ctx, vmDir)
	return nil
}
func (d *ReimsMacOSDriver) fyAction(ctx context.Context, name, action string, params map[string]any) (any, error) {
	switch action {
	case "insert", "eject", "upgrade_nvme":
		return nil, d.updateFyConfig(ctx, name, func(doc registry.VMConfig, cur reims.VMDetail) error {
			q := doc.Table("q35")
			switch action {
			case "insert":
				path := strings.TrimSpace(fyString(params["path"]))
				if path == "" {
					return errors.New("insert requires an installer path")
				}
				q["installer"] = path
			case "eject":
				delete(q, "installer")
			case "upgrade_nvme":
				if cur.HasInstaller {
					return registry.ErrInstallerAttached
				}
				q["disk_controller"] = "nvme"
			}
			return nil
		})
	case "finish_install":
		return d.finishFyInstall(ctx, name)
	case "enter_recovery", "update-opencore", "update_opencore":
		cur, release, err := d.lockFyVM(ctx, name, true)
		if err != nil {
			return nil, err
		}
		defer release()
		active, err := d.fyRuntime()
		if err != nil {
			return nil, err
		}
		show := action == "enter_recovery" || startprep.IsRecoveryMarkerActive(cur.Directory)
		if v, ok := params["boot_selection"].(bool); ok {
			show = v
		}
		if err = d.refreshFyPicker(ctx, cur, fyrun.ImgClient{Exe: active.ControlPath()}, show); err != nil {
			return nil, err
		}
		return map[string]any{"running": false}, nil
	default:
		return nil, fmt.Errorf("unknown macOS action %q", action)
	}
}

func (d *ReimsMacOSDriver) finishFyInstall(ctx context.Context, name string) (map[string]any, error) {
	var result map[string]any
	err := d.updateFyConfig(ctx, name, func(doc registry.VMConfig, cur reims.VMDetail) error {
		if cur.HasInstaller && cur.DiskController != "nvme" {
			return errors.New("finish the SATA installation in the previous release before changing storage")
		}
		if startprep.ReadRecoveryMarker(cur.Directory) != "" {
			if _, err := d.fyRuntime(); err != nil {
				return err
			}
		}
		delete(doc.Table("q35"), "installer")
		stripped := reims.StripProvisionArgs(reims.StripOfflineHelperArgs(cur.ExtraArgs))
		if stripped != cur.ExtraArgs {
			if err := applyFySettings(doc, reims.SetOpts{ExtraArgs: &stripped}); err != nil {
				return err
			}
		}
		// Keep the saved network selection, including an explicit offline choice.
		result = map[string]any{"running": false, "upgraded_nvme": false, "installer_ejected": cur.HasInstaller, "network_enabled": false, "disk_controller_from": cur.DiskController, "recovery_pending": false, "helper_stripped": stripped != cur.ExtraArgs}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Run heavy disk I/O (provision wipe and OpenCore ESP rebuild) under only
	// the per-VM lock so the global registry lock is not held across image I/O.
	cur, release, err := d.lockFyVM(ctx, name, true)
	if err != nil {
		return result, err
	}
	defer release()
	wipeErr := installer.SecureRemoveProvisionImage(cur.Directory)
	result["provision_wiped"] = wipeErr == nil
	if wipeErr != nil {
		result["provision_wipe_error"] = wipeErr.Error()
	}
	if startprep.ReadRecoveryMarker(cur.Directory) != "" {
		active, err := d.fyRuntime()
		if err != nil {
			return result, err
		}
		if err := d.refreshFyPicker(ctx, cur, fyrun.ImgClient{Exe: active.ControlPath()}, false); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (d *ReimsMacOSDriver) refreshFyPicker(ctx context.Context, cur reims.VMDetail, img fyrun.ImgClient, show bool) error {
	cfg, err := registry.ReadVMConfig(cur.Directory)
	if err != nil {
		return err
	}
	path := resolveOpenCoreImagePath(cur.Directory, cfg)
	if err = d.buildFyOpenCore(ctx, img, cur.Directory, path, cur.GuestLang, show); err != nil {
		return err
	}
	next := ""
	if show {
		next = "on"
	}
	startprep.WriteRecoveryMarker(cur.Directory, next)
	return nil
}

func verifyGraphics(path string, specs []opencore.KextSpec) error {
	current, err := opencore.GraphicsCurrent(path, specs)
	if err != nil {
		return err
	}
	if !current {
		return errors.New("OpenCore graphics driver verification failed")
	}
	return nil
}

func (d *ReimsMacOSDriver) buildFyOpenCore(ctx context.Context, img fyrun.ImgClient, dir, src, lang string, show bool) error {
	graphics, err := opencore.FyRunGraphics(img.Exe)
	if err != nil {
		return fmt.Errorf("graphics acceleration unavailable: update or reinstall FyRun with x86 guest drivers: %w", err)
	}
	asm := opencore.ESPAssembler{}
	dst := filepath.Join(dir, "opencore.qcow2")
	if src != "" {
		status, err := asm.Inspect(src)
		if err != nil {
			return err
		}
		if status.Classification != opencore.EFIClassStandard || !status.Ready {
			return errors.New("migrate to a standard VirtualSMC OpenCore image before updating recovery")
		}
		dst = src
	}
	cfg := d.getConfig()
	cache := installer.OpenCoreAssetCache{XDGCacheDir: cfg.XDGCacheDir()}
	assets, err := cache.EnsureOpenCoreAssets(ctx)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".fyrun-esp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	raw := filepath.Join(stage, "esp.raw")
	if src == "" {
		err = asm.Build(opencore.BuildOptions{ExtraKexts: graphics, OpenCoreZip: assets.OpenCoreZip, BinaryDataZip: assets.BinaryDataZip,
			LiluKextPath: assets.Kexts.LiluKextDir, VirtualSMCKextPath: assets.Kexts.VirtualSMCKextDir, GuestLang: lang, ShowPicker: show, GraphicalPicker: true, PickerTimeout: 5}, raw)
	} else {
		err = asm.Upgrade(src, opencore.UpgradeOptions{Graphics: graphics, OpenCoreZip: assets.OpenCoreZip, BinaryDataZip: assets.BinaryDataZip,
			LiluKextPath: assets.Kexts.LiluKextDir, VirtualSMCKextPath: assets.Kexts.VirtualSMCKextDir}, raw)
		if err == nil {
			err = setFyPicker(raw, show)
		}
	}
	if err != nil {
		return err
	}
	if lang != "" {
		if _, err = opencore.PatchImagePrevLang(ctx, raw, lang, "", nil); err != nil {
			return err
		}
	}
	result := raw
	if strings.EqualFold(filepath.Ext(dst), ".qcow2") {
		result = filepath.Join(stage, "esp.qcow2")
		if err = img.Convert(ctx, fyrun.ImgConvertOptions{Src: raw, SrcFormat: "raw", Dst: result, DstFormat: "qcow2"}); err != nil {
			return err
		}
	}
	status, err := asm.Inspect(result)
	if err != nil {
		return err
	}
	if !status.Ready || status.Classification != opencore.EFIClassStandard {
		return fmt.Errorf("VirtualSMC verification failed: %v %v", status.Issues, status.CustomReasons)
	}
	if err := verifyGraphics(result, graphics); err != nil {
		return err
	}
	return atomicWriteFromFile(dst, result)
}

// Upgrade preserves the source picker preference. Change just that boolean
// on the newly assembled, contiguous raw ESP before conversion. Keep the
// plist length constant so the FAT directory entry remains valid.
func setFyPicker(raw string, show bool) error {
	f, err := os.OpenFile(raw, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	r := diskfs.NewFileReader(f)
	esp, err := diskfs.FindGPTPartitionByType(r, diskfs.ESPTypeGUID)
	if err != nil {
		return err
	}
	fs, err := diskfs.OpenFAT32(r, esp.ByteOffset())
	if err != nil {
		return err
	}
	const plist = "EFI/OC/config.plist"
	e, err := fs.FindPath(plist)
	if err != nil {
		return err
	}
	if !fs.IsContiguous(e.FirstCluster, int64(e.Size)) {
		return errors.New("fragmented staged OpenCore config")
	}
	data, err := fs.ReadFile(plist)
	if err != nil {
		return err
	}
	match := regexp.MustCompile(`<key>ShowPicker</key>\s+<(?:true|false)/>`).FindAllIndex(data, -1)
	if len(match) != 1 {
		return errors.New("expected a single ShowPicker in staged OpenCore config")
	}
	part := data[match[0][0]:match[0][1]]
	tag := []byte("<false/>")
	if show {
		tag = []byte("<true/>")
	}
	start := bytes.LastIndexByte(part, '<')
	off := len(part) - len(tag)
	if off < start && !bytes.ContainsAny(part[off:start], " \t\r\n") {
		return errors.New("invalid OpenCore picker whitespace")
	}
	if off > start {
		part[start] = ' '
	}
	copy(part[off:], tag)
	_, err = f.WriteAt(part, int64(fs.ClusterOffset(e.FirstCluster))+int64(match[0][0]))
	return err
}
