//go:build linux

package host

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// linuxProbeVulkanGPUs reads the GPU list from `vulkaninfo --summary`, which is
// the standard Vulkan loader tool shipped by Mesa/NVIDIA on Linux. It keeps
// Reims-Go's host page useful without linking against libvulkan directly.
func linuxProbeVulkanGPUs() []GPUInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "vulkaninfo", "--summary").CombinedOutput()
	if err != nil {
		return nil
	}
	text := string(out)
	var gpus []GPUInfo
	for _, block := range strings.Split(text, "\nGPU") {
		if !strings.Contains(block, "deviceName") {
			continue
		}
		gpu := GPUInfo{Compat: GPUCompatUnknown}
		for _, line := range strings.Split(block, "\n") {
			key, value, found := strings.Cut(strings.TrimSpace(line), "=")
			if !found {
				continue
			}
			key = strings.ToLower(strings.TrimSpace(key))
			value = strings.TrimSpace(value)
			switch key {
			case "devicename":
				gpu.Name = value
			case "vendorid":
				gpu.VendorID = value
			case "deviceid":
				gpu.DeviceID = value
			case "driverversion":
				gpu.DriverVersion = value
			case "apiversion":
				gpu.VulkanVersion = value
			case "devicetype":
				switch {
				case strings.Contains(value, "DISCRETE"):
					gpu.Kind = GPUDiscrete
				case strings.Contains(value, "INTEGRATED"):
					gpu.Kind = GPUIntegrated
				case strings.Contains(value, "VIRTUAL"):
					gpu.Kind = GPUVirtual
				default:
					gpu.Kind = GPUUnknown
				}
			}
		}
		if gpu.Name == "" {
			continue
		}
		if gpu.Kind == "" {
			gpu.Kind = ClassifyGPU(gpu.Name)
		}
		if gpu.Kind != GPUVirtual {
			gpu.Compat = GPUCompatSupported
		}
		gpus = append(gpus, gpu)
	}
	return gpus
}
