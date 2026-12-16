package goldengate

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const amdUnifiedLayerName = "VK_LAYER_REIMS_amd_unified"

var ggPCIDeviceID = regexp.MustCompile(`^[0-9a-fA-F]{4}:[0-9a-fA-F]{4}$`)

type resolvedGPUEnv struct {
	TargetVendor string
	SelectedICD  string
	SelectedPCI  string
	LayerDir     string
}

func validateGPUSelector(gpu string) error {
	gpu = strings.TrimSpace(gpu)
	if gpu == "" || strings.EqualFold(gpu, "auto") || ggPCIDeviceID.MatchString(gpu) {
		return nil
	}
	if strings.HasSuffix(strings.ToLower(gpu), ".json") {
		info, err := os.Stat(gpu)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("invalid Vulkan ICD manifest %q", gpu)
		}
		return nil
	}
	return fmt.Errorf("unsupported GPU selector %q (expected auto, VID:DID, or Vulkan ICD .json)", gpu)
}

// pickDiscreteGPU picks the best discrete GPU first so dual-AMD systems
// (e.g. RX 9070 XT + Ryzen iGPU) never accidentally select the integrated GPU.
func pickDiscreteGPU(rep host.Report) *host.GPUInfo {
	if rep.RecommendedGPU != nil && rep.RecommendedGPU.Kind == host.GPUDiscrete && rep.RecommendedGPU.Compat != host.GPUCompatUnsupported {
		return rep.RecommendedGPU
	}
	for i := range rep.GPUs {
		g := &rep.GPUs[i]
		if g.Kind == host.GPUDiscrete && g.Compat != host.GPUCompatUnsupported {
			return g
		}
	}
	if rep.RecommendedGPU != nil {
		return rep.RecommendedGPU
	}
	if len(rep.GPUs) > 0 {
		return &rep.GPUs[0]
	}
	return nil
}

func resolveDiscreteAMDICD(gpu *host.GPUInfo) string {
	if gpu == nil {
		return ""
	}
	icd := strings.TrimSpace(gpu.VulkanICD)
	if icd == "" || !strings.EqualFold(gpu.VendorID, "1002") {
		return icd
	}
	// Prefer amdvlk.inf-packaged ICD when present so OpenGL/secondary AMD ICDs are skipped.
	low := strings.ToLower(icd)
	if strings.Contains(low, `\amdvlk.inf_`) || strings.Contains(low, `/amdvlk.inf_`) {
		return icd
	}
	matches, err := filepath.Glob(`C:\Windows\System32\DriverStore\FileRepository\amdvlk.inf_amd64_*\amdvlk64.json`)
	if err == nil && len(matches) == 1 {
		if info, statErr := os.Stat(matches[0]); statErr == nil && info.Mode().IsRegular() {
			return matches[0]
		}
	}
	return icd
}

func resolveGPUSelection(rep host.Report, selector string) resolvedGPUEnv {
	sel := strings.TrimSpace(selector)
	switch {
	case ggPCIDeviceID.MatchString(sel):
		vid, _, _ := strings.Cut(strings.ToLower(sel), ":")
		return resolvedGPUEnv{TargetVendor: vid, SelectedPCI: strings.ToLower(sel)}
	case strings.HasSuffix(strings.ToLower(sel), ".json"):
		vendor := ""
		if strings.Contains(strings.ToLower(sel), "amd") {
			vendor = "1002"
		}
		return resolvedGPUEnv{TargetVendor: vendor, SelectedICD: sel}
	}
	gpu := pickDiscreteGPU(rep)
	if gpu == nil {
		return resolvedGPUEnv{}
	}
	return resolvedGPUEnv{
		TargetVendor: strings.ToLower(gpu.VendorID),
		SelectedICD:  resolveDiscreteAMDICD(gpu),
	}
}

func findRustcExecutable() string {
	if p, err := exec.LookPath("rustc"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, ".cargo", "bin", "rustc.exe")
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
			return cand
		}
	}
	return ""
}

func findLocalReimsManagerAMDLayerDLL(sourceVMDir string) string {
	var cands []string
	if strings.TrimSpace(sourceVMDir) != "" {
		cands = append(cands, filepath.Join(sourceVMDir, "tools", "vulkan-layer", "reims_amd_unified_layer.dll"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if matches, err := filepath.Glob(filepath.Join(home, "Documents", "Reims", "Virtual Machines", "*", "tools", "vulkan-layer", "reims_amd_unified_layer.dll")); err == nil {
			cands = append(cands, matches...)
		}
	}
	for _, cand := range cands {
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return cand
		}
	}
	return ""
}

func extractZipFileTo(zipPath, memberName, dstPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if !strings.EqualFold(filepath.Base(f.Name), memberName) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(rc)
		closeErr := rc.Close()
		if readErr != nil || closeErr != nil {
			return fmt.Errorf("read %s from zip: %w", memberName, readErr)
		}
		return atomicfile.Write(dstPath, data, 0o644)
	}
	return fmt.Errorf("%s not found in %s", memberName, zipPath)
}

// ensureAMDUnifiedLayer stages VkLayer_reims_amd_unified.json and its DLL in
// <dataRoot>/tools/goldengate/vulkan-layer/, copying from sourceVMDir / ReimsManager,
// downloading the prebuilt SHA-256-verified Win64 layer archive, or compiling with rustc.
func ensureAMDUnifiedLayer(ctx context.Context, cfg *config.Config, sourceVMDir string) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.DataRoot) == "" {
		return "", nil
	}
	layerDir := filepath.Join(cfg.DataRoot, "tools", "goldengate", "vulkan-layer")
	if err := os.MkdirAll(layerDir, 0o755); err != nil {
		return "", err
	}
	srcPath := filepath.Join(layerDir, "reims_amd_unified_layer.rs")
	jsonPath := filepath.Join(layerDir, "VkLayer_reims_amd_unified.json")
	dllPath := filepath.Join(layerDir, "reims_amd_unified_layer.dll")
	if err := atomicfile.Write(srcPath, amdLayerSource, 0o644); err != nil {
		return "", err
	}
	if err := atomicfile.Write(jsonPath, amdLayerManifest, 0o644); err != nil {
		return "", err
	}
	if info, err := os.Stat(dllPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return layerDir, nil
	}
	if cand := findLocalReimsManagerAMDLayerDLL(sourceVMDir); cand != "" {
		if err := copyRegularFile(cand, dllPath); err == nil {
			return layerDir, nil
		}
	}
	var dlErr error
	if zipPath, err := ensurePinnedFile(ctx, newDownloadClient(), filepath.Join(cfg.XDGDataDir(), "goldengate", "cache"), pinnedAMDUnifiedLayer, nil); err != nil {
		dlErr = err
	} else if err := extractZipFileTo(zipPath, "reims_amd_unified_layer.dll", dllPath); err != nil {
		dlErr = err
	} else {
		return layerDir, nil
	}
	rustc := findRustcExecutable()
	if rustc == "" {
		return "", fmt.Errorf("reims_amd_unified_layer.dll unavailable (%v) and rustc is not installed", dlErr)
	}
	cmd := exec.CommandContext(ctx, rustc, "--edition", "2021", "-O", "--crate-type", "cdylib", srcPath, "-o", dllPath)
	host.HideConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("compile %s: %w (%s)", dllPath, err, strings.TrimSpace(string(out)))
	}
	return layerDir, nil
}

// buildLaunchEnv scopes Vulkan ICD pinning and the AMD unified-memory layer
// strictly to the child QEMU process so reims-go's host Vulkan probe stays clean.
func buildLaunchEnv(baseEnv []string, engineBinDir string, resolved resolvedGPUEnv, enableAMDLayer bool) []string {
	dropKeys := map[string]bool{
		"REIMS_VGPU_STATS":      true,
		"REIMS_VGPU_WINDOW":     true,
		"VK_ADD_LAYER_PATH":     true,
		"VK_INSTANCE_LAYERS":    true,
		"MESA_VK_DEVICE_SELECT": true,
		"VK_LOADER_DEVICE_SELECT": true,
		"VK_ICD_FILENAMES":      true,
		"VK_DRIVER_FILES":       true,
	}
	setKeys := map[string]string{
		"REIMS_VGPU_LOG": "warn",
	}
	if resolved.SelectedPCI != "" {
		setKeys["MESA_VK_DEVICE_SELECT"] = resolved.SelectedPCI
		setKeys["VK_LOADER_DEVICE_SELECT"] = resolved.SelectedPCI
	} else if resolved.SelectedICD != "" {
		setKeys["VK_ICD_FILENAMES"] = resolved.SelectedICD
		setKeys["VK_DRIVER_FILES"] = resolved.SelectedICD
	}
	if enableAMDLayer && strings.EqualFold(resolved.TargetVendor, "1002") && resolved.LayerDir != "" {
		setKeys["VK_ADD_LAYER_PATH"] = resolved.LayerDir
		setKeys["VK_INSTANCE_LAYERS"] = amdUnifiedLayerName
	}

	out := make([]string, 0, len(baseEnv)+len(setKeys)+1)
	seenPath := false
	for _, kv := range baseEnv {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		if strings.EqualFold(k, "PATH") {
			if engineBinDir != "" {
				out = append(out, k+"="+engineBinDir+string(os.PathListSeparator)+v)
			} else {
				out = append(out, kv)
			}
			seenPath = true
			continue
		}
		skip := false
		for dk := range dropKeys {
			if strings.EqualFold(k, dk) {
				skip = true
				break
			}
		}
		for sk := range setKeys {
			if strings.EqualFold(k, sk) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	if !seenPath && engineBinDir != "" {
		out = append(out, "PATH="+engineBinDir)
	}
	for _, k := range []string{
		"REIMS_VGPU_LOG", "MESA_VK_DEVICE_SELECT", "VK_LOADER_DEVICE_SELECT",
		"VK_ICD_FILENAMES", "VK_DRIVER_FILES", "VK_ADD_LAYER_PATH", "VK_INSTANCE_LAYERS",
	} {
		if v, ok := setKeys[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}
