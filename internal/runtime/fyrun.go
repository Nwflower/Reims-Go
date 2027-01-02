package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
)

// CheckFyRun checks the common control plane without imposing any guest's
// graphics requirements on Linux or Android.
func (r Installed) CheckFyRun() error {
	if err := CheckCompatibility(FyRunKind, "^1.0.0", r); err != nil {
		return err
	}
	if err := validateHostPlatform(r.Manifest); err != nil {
		return err
	}
	if r.Dir == "" || !samePath(r.ControlPath(), executablePath(r.Dir, "bin", "fyrun")) {
		return errors.New("invalid FyRun control executable")
	}
	return validateKindRequiredFiles(r.Dir, KindSpec{
		Kind: FyRunKind, RequiredFiles: []string{"bin/" + filepath.Base(r.ControlPath())},
	}, true)
}

var ErrFyRunX86Graphics = errors.New("graphics acceleration unavailable: update or reinstall FyRun with x86 guest drivers")

// CheckFyRunMacOS verifies the installed Q35 payload. The declaration alone
// cannot establish readiness after a partial install or manual file removal.
func (r Installed) CheckFyRunMacOS() error {
	if err := r.CheckFyRun(); err != nil {
		return err
	}
	if HostRuntimePlatform() != "windows-x86_64" || !r.Manifest.HasCapability(FyRunMacOSCapability) {
		return fmt.Errorf("FyRun %s does not support %s on this host", r.Commit, FyRunMacOSCapability)
	}
	const rom = "share/ReimsGraphics.rom"
	if err := validateKindRequiredFiles(r.Dir, KindSpec{
		Kind: FyRunKind, RequiredFiles: []string{"bin/reims_vgpu_c.dll", rom},
	}, true); err != nil {
		return err
	}
	if err := validateKindRequiredFiles(r.Dir, KindSpec{Kind: FyRunKind, RequiredFiles: []string{
		"share/x86/set.toml",
		"share/x86/Graft.kext/Contents/Info.plist", "share/x86/Graft.kext/Contents/MacOS/Graft",
		"share/x86/ReimsGraphics.kext/Contents/Info.plist", "share/x86/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics",
		"share/x86/RgfxGate.kext/Contents/Info.plist", "share/x86/RgfxGate.kext/Contents/MacOS/RgfxGate",
	}}, true); err != nil {
		return fmt.Errorf("%w: %v", ErrFyRunX86Graphics, err)
	}
	info, err := os.Stat(filepath.Join(r.Dir, rom))
	if err != nil {
		return err
	}
	if info.Size() > 16<<20 {
		return errors.New("FyRun graphics ROM exceeds 16 MiB")
	}
	return nil
}

// CheckFyRunArm64MacOS verifies that the installed FyRun runtime advertises
// native ARM64 vmapple support on Windows x64. Unlike Q35 x86_64, vmapple does
// not require a PCI option ROM; reims_vgpu_c.dll may be bundled or supplied via
// REIMS_FYRUN_GPU_DLL.
func (r Installed) CheckFyRunArm64MacOS() error {
	if err := r.CheckFyRun(); err != nil {
		return err
	}
	if HostRuntimePlatform() != "windows-x86_64" || !r.Manifest.HasCapability(FyRunArm64MacOSCapability) {
		return fmt.Errorf("FyRun %s does not support %s on this host", r.Commit, FyRunArm64MacOSCapability)
	}
	return nil
}

// CheckFyRunArm64Restore verifies the bundled zero-env-var ARM64 macOS restore
// and Ambrosia graphics payload (reims_vgpu_c.dll, reims-restore.exe,
// ReimsGraphics.elf, and the three ARM64e kexts).
func (r Installed) CheckFyRunArm64Restore() error {
	if err := r.CheckFyRunArm64MacOS(); err != nil {
		return err
	}
	if !r.Manifest.HasCapability(FyRunArm64RestoreCapability) {
		return fmt.Errorf("FyRun %s does not support %s on this host", r.Commit, FyRunArm64RestoreCapability)
	}
	return validateKindRequiredFiles(r.Dir, KindSpec{
		Kind: FyRunKind,
		RequiredFiles: []string{
			"bin/reims_vgpu_c.dll",
			"bin/reims-restore.exe",
			"share/arm64/ReimsGraphics.elf",
			"share/arm64/Graft-arm64e.kext/Contents/Info.plist",
			"share/arm64/Graft-arm64e.kext/Contents/MacOS/Graft",
			"share/arm64/ReimsGraphics.kext/Contents/Info.plist",
			"share/arm64/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics",
			"share/arm64/RgfxGate.kext/Contents/Info.plist",
			"share/arm64/RgfxGate.kext/Contents/MacOS/RgfxGate",
		},
	}, true)
}

func isTransientWindowsRenameErr(err error) bool {
	if err == nil || goruntime.GOOS != "windows" {
		return false
	}
	m := strings.ToLower(err.Error())
	return errors.Is(err, os.ErrPermission) || strings.Contains(m, "access is denied") || strings.Contains(m, "being used by another process")
}

func legacyDefaultSupersededByFyRun(list []Installed) bool {
	if HostRuntimePlatform() != "windows-x86_64" {
		return false
	}
	for _, item := range list {
		if item.Kind == FyRunKind && item.CheckFyRunMacOS() == nil {
			return true
		}
	}
	return false
}

func checkRemovableSelection(current config.Config, list []Installed, multiState MultiKindState, match Installed) error {
	if match.Kind == DefaultKind && legacyDefaultSupersededByFyRun(list) {
		return nil
	}
	selected := strings.TrimPrefix(current.ActiveRuntime, DefaultKind+"/")
	kindSelected := multiState.ActiveForKind(match.Kind)
	if match.Active ||
		(kindSelected != "" && (kindSelected == match.Commit || kindSelected == match.Kind+"/"+match.Commit)) ||
		(match.Kind == DefaultKind && (selected == match.Commit || selected == match.Commit+wire2Suffix)) {
		return fmt.Errorf("%w: %s", ErrRemoveActive, match.Commit)
	}
	// Removing files does not execute a runtime. Use the inventory and saved
	// selection so that damage in an unrelated installation cannot prevent removal.
	active := lookupSelection(list, current.ActiveRuntime)
	if active == nil || active.Kind != DefaultKind {
		active = fallbackRuntime(list, DefaultKind, current.ActiveRuntime)
	}
	if active != nil && (samePath(active.Dir, match.Dir) || active.BundledWith == match.Commit && match.Kind == DefaultKind) {
		return fmt.Errorf("%w: %s", ErrRemoveActive, match.Commit)
	}
	return nil
}

func clearRemovedLegacySelection(cfg *config.Config, multiState MultiKindState, match Installed) {
	if cfg == nil || match.Kind != DefaultKind {
		return
	}
	selected := strings.TrimPrefix(cfg.ActiveRuntime, DefaultKind+"/")
	kindSelected := multiState.ActiveForKind(DefaultKind)
	cleared := false
	if kindSelected == match.Commit || kindSelected == match.Commit+wire2Suffix || kindSelected == DefaultKind+"/"+match.Commit {
		multiState.SetActiveForKind(DefaultKind, "")
		_ = SaveMultiKindState(cfg, multiState)
		cleared = true
	}
	if selected == match.Commit || selected == match.Commit+wire2Suffix {
		cfg.ActiveRuntime = ""
		cleared = true
	}
	if !cleared || cfg.DataRoot == "" {
		return
	}
	saved, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
	if err != nil {
		return
	}
	savedSelected := strings.TrimPrefix(saved.ActiveRuntime, DefaultKind+"/")
	if savedSelected == match.Commit || savedSelected == match.Commit+wire2Suffix {
		saved.ActiveRuntime = ""
		_ = config.Save("", saved)
	}
}
