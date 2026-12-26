//go:build linux

package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type linuxVulkanICD struct {
	ICD struct {
		LibraryPath string `json:"library_path"`
		APIVersion  string `json:"api_version"`
	} `json:"ICD"`
}

// ProbeVulkanGPUs lists registered Linux Vulkan ICD manifests.
// Note: this inspects ICD manifest files rather than enumerating physical GPUs
// through libvulkan, so adapter compatibility remains unknown until runtime.
func ProbeVulkanGPUs() []GPUInfo {
	var files []string
	for _, env := range []string{"VK_DRIVER_FILES", "VK_ICD_FILENAMES"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			files = append(files, filepath.SplitList(v)...)
		}
	}
	if len(files) == 0 {
		for _, dir := range []string{"/usr/share/vulkan/icd.d", "/etc/vulkan/icd.d", "/usr/local/share/vulkan/icd.d"} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
					continue
				}
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
	}
	seen := map[string]bool{}
	var out []GPUInfo
	for _, path := range files {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		gpu, ok := readLinuxVulkanICD(path)
		if !ok {
			continue
		}
		out = append(out, gpu)
	}
	return out
}

func readLinuxVulkanICD(path string) (GPUInfo, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return GPUInfo{}, false
	}
	return parseLinuxVulkanICD(path, raw)
}

func parseLinuxVulkanICD(path string, raw []byte) (GPUInfo, bool) {
	var icd linuxVulkanICD
	if json.Unmarshal(raw, &icd) != nil || strings.TrimSpace(icd.ICD.LibraryPath) == "" {
		return GPUInfo{}, false
	}
	name := linuxICDName(path, icd.ICD.LibraryPath)
	return GPUInfo{
		Name:          name,
		VulkanICD:     path,
		Kind:          ClassifyGPU(name),
		VulkanVersion: icd.ICD.APIVersion,
		Compat:        GPUCompatUnknown,
	}, true
}

func linuxICDName(path, library string) string {
	base := strings.ToLower(filepath.Base(path) + " " + library)
	switch {
	case strings.Contains(base, "nvidia"):
		return "NVIDIA"
	case strings.Contains(base, "radeon") || strings.Contains(base, "amd"):
		return "AMD Radeon"
	case strings.Contains(base, "intel"):
		return "Intel Graphics"
	case strings.Contains(base, "lvp") || strings.Contains(base, "lavapipe") || strings.Contains(base, "llvmpipe"):
		return "llvmpipe"
	default:
		return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
}
