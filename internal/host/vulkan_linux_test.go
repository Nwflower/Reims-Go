//go:build linux

package host

import "testing"

func TestParseLinuxVulkanICD(t *testing.T) {
	gpu, ok := parseLinuxVulkanICD("/usr/share/vulkan/icd.d/nvidia_icd.json", []byte(`{"ICD":{"library_path":"libGLX_nvidia.so.0","api_version":"1.4.357"}}`))
	if !ok || gpu.Name != "NVIDIA" || gpu.Kind != GPUDiscrete || gpu.VulkanVersion != "1.4.357" || gpu.Compat != GPUCompatUnknown {
		t.Fatalf("nvidia ICD = %+v ok=%v", gpu, ok)
	}
	if _, ok := parseLinuxVulkanICD("bad.json", []byte(`{}`)); ok {
		t.Fatal("empty ICD must be rejected")
	}
}
