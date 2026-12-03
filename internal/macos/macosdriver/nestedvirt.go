package macosdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/amdhv"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

const amdStateFile = ".reims-go-amdhv.json"
const amdSourceFile = ".reims-go-amdhv-source.json"
const amdCPU = "host,vendor=AuthenticAMD,svm=on,npt=on,invtsc=on,vmware-cpuid-freq=on,check"

type amdBootState struct {
	Config      opencore.AMDConfigState `json:"config"`
	Source      amdhv.Provenance        `json:"source"`
	CPUs        int                     `json:"cpus"`
	ImageSHA256 string                  `json:"image_sha256"`
}

func (d *ReimsMacOSDriver) prepareNestedVirt(ctx context.Context, cfg config.Config, active rt.Installed, cur reims.VMDetail, userArgs string, rep host.Report, in *plugin.StartIntent, log io.Writer) error {
	setting, err := vmstart.ReadVMNestedVirt(cur.Directory)
	if err != nil {
		return fmt.Errorf("read nested virtualization setting: %w", err)
	}
	statePath := filepath.Join(cur.Directory, amdStateFile)
	var saved amdBootState
	data, err := os.ReadFile(statePath)
	if err == nil {
		if err := json.Unmarshal(data, &saved); err != nil {
			return fmt.Errorf("read AMDHV rollback state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if setting.Enabled && (!rep.NestedVirtualizationAvailable() || strings.Contains(userArgs, "kernel-irqchip=off")) {
		return fmt.Errorf("nested virtualization requires WHPX nested VMX or SVM/NPT and the kernel interrupt controller")
	}
	amd := setting.Enabled && rep.WHPXCaps.NestedSVM
	if amd {
		if err := plugin.ValidateArgFragment(amdFragment(in.PluginID)); err != nil {
			return fmt.Errorf("AMD nested CPU arguments rejected: %w", err)
		}
		tokens := plugin.SplitShellTokens(userArgs)
		for _, token := range tokens {
			if token == "-cpu" || strings.HasPrefix(token, "-cpu=") {
				return fmt.Errorf("remove the manual -cpu override before enabling managed AMD nested virtualization")
			}
		}
	}
	if !amd && len(saved.Config.Original) == 0 {
		AppendNestedVirtIntent(in, cfg.Locale, cur.Directory, userArgs, rep)
		return nil
	}
	ocPath := opencore.ResolveOpenCorePath(cur.Directory)
	if ocPath == "" {
		return fmt.Errorf("AMDHV requires an OpenCore image")
	}
	var assets amdhv.Assets
	if amd {
		assets, err = selectedAMDAssets(ctx, cfg, cur.Directory, log)
		if err != nil {
			return err
		}
		startLog(log, fmt.Sprintf("AMDHV %s (%s); AMD Vanilla %s", assets.Provenance.Tag, assets.Provenance.Commit, assets.Provenance.PatchCommit))
		if hash, err := amdhv.FileSHA256(ocPath); err == nil && hash == saved.ImageSHA256 && saved.Source == assets.Provenance && saved.CPUs == cur.CPUs {
			appendAMDIntent(in)
			return nil
		}
	}
	original, err := opencore.ReadConfigPlist(ocPath)
	if err != nil {
		return err
	}
	patched, rollback, err := opencore.ConfigureAMD(original, assets.Patches, cur.CPUs, amd, saved.Config)
	if err != nil {
		return err
	}
	if amd {
		if err := backupAMDImage(ocPath); err != nil {
			return err
		}
		// 先持久化回退字段；中断后仍可从原始或已修改的 EFI 安全重试。
		saved = amdBootState{Config: rollback, Source: assets.Provenance, CPUs: cur.CPUs}
		if err := writeAMDState(statePath, saved); err != nil {
			return err
		}
	}
	if !bytes.Equal(original, patched) || amd {
		files := assets.Files
		if files == nil {
			files = map[string][]byte{}
		}
		files["EFI/OC/config.plist"] = patched
		if err := opencore.RewriteImageFiles(ctx, ocPath, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), files); err != nil {
			return fmt.Errorf("prepare AMDHV OpenCore: %w", err)
		}
	}
	if amd {
		saved.ImageSHA256, err = amdhv.FileSHA256(ocPath)
		if err != nil {
			return err
		}
		if err := writeAMDState(statePath, saved); err != nil {
			return err
		}
		appendAMDIntent(in)
	} else {
		if err := os.Remove(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		AppendNestedVirtIntent(in, cfg.Locale, cur.Directory, userArgs, rep)
	}
	return nil
}

func appendAMDIntent(in *plugin.StartIntent) {
	in.ClearKeys = append(in.ClearKeys, keyNestedVirt)
	in.Args = append(in.Args, amdFragment(in.PluginID))
}

func amdFragment(owner string) plugin.ArgFragment {
	return plugin.ArgFragment{PluginID: owner, Key: keyNestedVirt,
		Tokens: []string{"-cpu", amdCPU}, Builtin: true, Priority: 90}
}

func selectLatestAMDAssets(ctx context.Context, cfg config.Config, vmDir string, log io.Writer) (amdhv.Assets, error) {
	startLog(log, "AMDHV: downloading the latest release and AMD Vanilla patches")
	assets, warning, err := amdhv.DefaultSource().Latest(ctx, filepath.Join(cfg.XDGCacheDir(), "amdhv"))
	if err != nil {
		return assets, err
	}
	if warning != "" {
		startLog(log, warning)
	}
	data, err := json.MarshalIndent(assets.Provenance, "", "  ")
	if err != nil {
		return assets, err
	}
	if err := writeAMDJSON(filepath.Join(vmDir, amdSourceFile), data); err != nil {
		return assets, err
	}
	return assets, nil
}

func selectedAMDAssets(ctx context.Context, cfg config.Config, vmDir string, log io.Writer) (amdhv.Assets, error) {
	data, err := os.ReadFile(filepath.Join(vmDir, amdSourceFile))
	if errors.Is(err, os.ErrNotExist) {
		// 兼容旧客户端保存的启用标志，仅在尚未安装时完成一次初始化。
		return selectLatestAMDAssets(ctx, cfg, vmDir, log)
	}
	if err != nil {
		return amdhv.Assets{}, err
	}
	var source amdhv.Provenance
	if err := json.Unmarshal(data, &source); err != nil {
		return amdhv.Assets{}, err
	}
	assets, err := amdhv.Load(filepath.Join(cfg.XDGCacheDir(), "amdhv"), source)
	if err != nil {
		return assets, fmt.Errorf("AMDHV files unavailable; disable and enable nested virtualization to download again: %w", err)
	}
	return assets, nil
}

func writeAMDState(path string, state amdBootState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeAMDJSON(path, data)
}

func writeAMDJSON(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".amdhv-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func backupAMDImage(image string) error {
	backup := image + ".before-amdhv"
	if _, err := os.Stat(backup); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	src, err := os.Open(image)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	err = errors.Join(copyErr, dst.Sync(), dst.Close())
	if err != nil {
		return errors.Join(err, os.Remove(backup))
	}
	return nil
}
